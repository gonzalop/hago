package registry

import (
	"crypto/rand"
	"encoding/hex"
	"math"
	"sort"
	"strings"
	"time"
	"unicode"

	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/storage"
)

const migrationEpochISO = "1970-01-01T00:00:00+00:00"

func setDefault(d *pyval.Dict, key string, val any) {
	if _, ok := d.GetStr(key); !ok {
		d.Set(key, val)
	}
}

func randomUUIDHex() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return hex.EncodeToString(b[:])
}

func deepCopyPyval(v any) any {
	b, err := pyval.Orjson(v)
	if err != nil {
		return v
	}
	cp, err := pyval.FromJSON(b)
	if err != nil {
		return v
	}
	return cp
}

// migrateAreas is AreaRegistryStore._async_migrate_func (1.1 → 1.9).
func migrateAreas(oldMajor, oldMinor int, oldData any) (any, error) {
	if oldMajor > areaVersion {
		return nil, &storage.UnsupportedVersionError{Key: AreaStorageKey, Found: oldMajor, Max: areaVersion}
	}
	d, ok := oldData.(*pyval.Dict)
	if !ok {
		return oldData, nil
	}
	areasRaw, _ := d.GetStr("areas")
	areas, ok := areasRaw.(*pyval.List)
	if !ok {
		return d, nil
	}
	if oldMajor < 2 {
		if oldMinor < 2 {
			for _, it := range areas.Items {
				if a, ok := it.(*pyval.Dict); ok {
					setDefault(a, "picture", nil)
				}
			}
		}
		if oldMinor < 3 {
			for _, it := range areas.Items {
				if a, ok := it.(*pyval.Dict); ok {
					a.Set("aliases", pyval.NewList())
				}
			}
		}
		if oldMinor < 4 {
			for _, it := range areas.Items {
				if a, ok := it.(*pyval.Dict); ok {
					a.Set("icon", nil)
				}
			}
		}
		if oldMinor < 5 {
			for _, it := range areas.Items {
				if a, ok := it.(*pyval.Dict); ok {
					a.Set("floor_id", nil)
				}
			}
		}
		if oldMinor < 6 {
			for _, it := range areas.Items {
				if a, ok := it.(*pyval.Dict); ok {
					a.Set("labels", pyval.NewList())
				}
			}
		}
		if oldMinor < 7 {
			for _, it := range areas.Items {
				if a, ok := it.(*pyval.Dict); ok {
					a.Set("created_at", migrationEpochISO)
					a.Set("modified_at", migrationEpochISO)
				}
			}
		}
		if oldMinor < 8 {
			for _, it := range areas.Items {
				if a, ok := it.(*pyval.Dict); ok {
					a.Set("humidity_entity_id", nil)
					a.Set("temperature_entity_id", nil)
				}
			}
		}
		if oldMinor < 9 {
			sort.SliceStable(areas.Items, func(i, j int) bool {
				ai, _ := areas.Items[i].(*pyval.Dict)
				aj, _ := areas.Items[j].(*pyval.Dict)
				ni, _ := dictStr(ai, "name")
				nj, _ := dictStr(aj, "name")
				return strings.ToLower(ni) < strings.ToLower(nj)
			})
		}
	}
	return d, nil
}

// migrateFloors is FloorRegistryStore._async_migrate_func (1.1 → 1.3).
func migrateFloors(oldMajor, oldMinor int, oldData any) (any, error) {
	if oldMajor > floorVersion {
		return nil, &storage.UnsupportedVersionError{Key: FloorStorageKey, Found: oldMajor, Max: floorVersion}
	}
	d, ok := oldData.(*pyval.Dict)
	if !ok {
		return oldData, nil
	}
	floorsRaw, _ := d.GetStr("floors")
	floors, ok := floorsRaw.(*pyval.List)
	if !ok {
		return d, nil
	}
	if oldMajor == 1 {
		if oldMinor < 2 {
			for _, it := range floors.Items {
				if f, ok := it.(*pyval.Dict); ok {
					f.Set("created_at", migrationEpochISO)
					f.Set("modified_at", migrationEpochISO)
				}
			}
		}
		if oldMinor < 3 {
			floorLevel := func(f *pyval.Dict) float64 {
				if f == nil {
					return math.Inf(1)
				}
				v, ok := f.GetStr("level")
				if !ok || v == nil {
					return math.Inf(1)
				}
				switch n := v.(type) {
				case int64:
					return -float64(n)
				case float64:
					return -n
				default:
					return math.Inf(1)
				}
			}
			sort.SliceStable(floors.Items, func(i, j int) bool {
				fi, _ := floors.Items[i].(*pyval.Dict)
				fj, _ := floors.Items[j].(*pyval.Dict)
				li, lj := floorLevel(fi), floorLevel(fj)
				if li != lj {
					return li < lj
				}
				ni, _ := dictStr(fi, "name")
				nj, _ := dictStr(fj, "name")
				return strings.ToLower(ni) < strings.ToLower(nj)
			})
		}
	}
	return d, nil
}

// migrateLabels is LabelRegistryStore._async_migrate_func (1.1 → 1.2).
func migrateLabels(oldMajor, oldMinor int, oldData any) (any, error) {
	if oldMajor > labelVersion {
		return nil, &storage.UnsupportedVersionError{Key: LabelStorageKey, Found: oldMajor, Max: labelVersion}
	}
	d, ok := oldData.(*pyval.Dict)
	if !ok {
		return oldData, nil
	}
	labelsRaw, _ := d.GetStr("labels")
	labels, ok := labelsRaw.(*pyval.List)
	if !ok {
		return d, nil
	}
	if oldMajor == 1 && oldMinor < 2 {
		for _, it := range labels.Items {
			if l, ok := it.(*pyval.Dict); ok {
				l.Set("created_at", migrationEpochISO)
				l.Set("modified_at", migrationEpochISO)
			}
		}
	}
	return d, nil
}

// migrateCategories is CategoryRegistryStore._async_migrate_func (1.1 → 1.2).
func migrateCategories(oldMajor, oldMinor int, oldData any) (any, error) {
	if oldMajor > categoryVersion {
		return nil, &storage.UnsupportedVersionError{Key: CategoryStorageKey, Found: oldMajor, Max: categoryVersion}
	}
	d, ok := oldData.(*pyval.Dict)
	if !ok {
		return oldData, nil
	}
	catsRaw, _ := d.GetStr("categories")
	cats, ok := catsRaw.(*pyval.Dict)
	if !ok {
		return d, nil
	}
	if oldMajor == 1 && oldMinor < 2 {
		for _, val := range cats.Values() {
			list, ok := val.(*pyval.List)
			if !ok {
				continue
			}
			for _, it := range list.Items {
				if c, ok := it.(*pyval.Dict); ok {
					c.Set("created_at", migrationEpochISO)
					c.Set("modified_at", migrationEpochISO)
				}
			}
		}
	}
	return d, nil
}

// migrateIssues is IssueRegistryStore._async_migrate_func (1.1 → 1.4).
func migrateIssues(oldMajor, oldMinor int, oldData any) (any, error) {
	if oldMajor > issueVersion {
		return nil, &storage.UnsupportedVersionError{Key: IssueStorageKey, Found: oldMajor, Max: issueVersion}
	}
	d, ok := oldData.(*pyval.Dict)
	if !ok {
		return oldData, nil
	}
	issuesRaw, _ := d.GetStr("issues")
	issues, ok := issuesRaw.(*pyval.List)
	if !ok {
		return d, nil
	}
	if oldMajor == 1 {
		if oldMinor < 2 {
			for _, it := range issues.Items {
				if iss, ok := it.(*pyval.Dict); ok {
					iss.Set("is_persistent", false)
				}
			}
		}
		if oldMinor < 3 {
			for _, it := range issues.Items {
				if iss, ok := it.(*pyval.Dict); ok {
					iss.Set("config_entry_id", nil)
				}
			}
		}
		if oldMinor < 4 {
			for _, it := range issues.Items {
				if iss, ok := it.(*pyval.Dict); ok {
					iss.Set("config_subentry_id", nil)
				}
			}
		}
	}
	return d, nil
}

func dictStr(d *pyval.Dict, key string) (string, bool) {
	if d == nil {
		return "", false
	}
	v, ok := d.GetStr(key)
	if !ok {
		return "", false
	}
	s, ok := v.(string)
	return s, ok
}

func normalizeStoredConnections(v any) *pyval.List {
	list, ok := v.(*pyval.List)
	if !ok {
		return pyval.NewList()
	}
	out := make([]any, 0, len(list.Items))
	for _, it := range list.Items {
		pair, ok := it.(*pyval.List)
		if !ok || len(pair.Items) != 2 {
			out = append(out, it)
			continue
		}
		typ, _ := pair.Items[0].(string)
		val, _ := pair.Items[1].(string)
		if typ == ConnectionNetworkMAC {
			val = FormatMAC(val)
		}
		out = append(out, pyval.NewList(typ, val))
	}
	return pyval.NewList(out...)
}

func migrateDeviceDisabledBy(device *pyval.Dict, configEntryDisabled bool) {
	dis, _ := device.GetStr("disabled_by")
	if !configEntryDisabled {
		if s, ok := dis.(string); ok && s == "config_entry" {
			device.Set("disabled_by", nil)
		}
		return
	}
	if dis == nil {
		device.Set("disabled_by", "config_entry")
	}
}

type entrySubPair struct {
	entryID    string
	subentryID any // nil or string
}

func extractConfigEntrySubentryPairs(device *pyval.Dict) []entrySubPair {
	raw, ok := device.GetStr("config_entries_subentries")
	if !ok {
		return nil
	}
	m, ok := raw.(*pyval.Dict)
	if !ok {
		return nil
	}
	pairs := make([]entrySubPair, 0, m.Len())
	for i := range m.Len() {
		k, v := m.At(i)
		entryID, ok := k.(string)
		if !ok {
			continue
		}
		var chosen any
		if subs, ok := v.(*pyval.List); ok {
			for _, s := range subs.Items {
				if s != nil {
					chosen = s
					break
				}
			}
		}
		pairs = append(pairs, entrySubPair{entryID: entryID, subentryID: chosen})
	}
	return pairs
}

// migrateDevices is DeviceRegistryStore._async_migrate_func (1.1 → 3.4).
func (r *Registries) migrateDevices(oldMajor, oldMinor int, oldData any) (any, error) {
	if oldMajor > deviceVersion {
		return nil, &storage.UnsupportedVersionError{Key: DeviceStorageKey, Found: oldMajor, Max: deviceVersion}
	}
	d, ok := oldData.(*pyval.Dict)
	if !ok {
		return oldData, nil
	}
	devicesRaw, _ := d.GetStr("devices")
	devicesList, _ := devicesRaw.(*pyval.List)
	if devicesList == nil {
		devicesList = pyval.NewList()
		d.Set("devices", devicesList)
	}
	deletedRaw, hasDel := d.GetStr("deleted_devices")
	var deletedList *pyval.List
	if hasDel {
		deletedList, _ = deletedRaw.(*pyval.List)
	}
	if deletedList == nil {
		deletedList = pyval.NewList()
		d.Set("deleted_devices", deletedList)
	}

	if oldMajor < 3 {
		if oldMinor < 2 {
			for _, it := range devicesList.Items {
				dev, ok := it.(*pyval.Dict)
				if !ok {
					continue
				}
				setDefault(dev, "area_id", nil)
				setDefault(dev, "configuration_url", nil)
				setDefault(dev, "disabled_by", nil)
				if et, ok := dictStr(dev, "entry_type"); ok && et == "service" {
					dev.Set("entry_type", "service")
				} else {
					dev.Set("entry_type", nil)
				}
				setDefault(dev, "name_by_user", nil)
				hub, _ := dev.GetStr("hub_device_id")
				setDefault(dev, "via_device_id", hub)
			}
			for _, it := range deletedList.Items {
				if dev, ok := it.(*pyval.Dict); ok {
					setDefault(dev, "orphaned_timestamp", nil)
				}
			}
		}
		if oldMinor < 3 {
			for _, it := range devicesList.Items {
				if dev, ok := it.(*pyval.Dict); ok {
					dev.Set("hw_version", nil)
				}
			}
		}
		if oldMinor < 4 {
			for _, it := range devicesList.Items {
				if dev, ok := it.(*pyval.Dict); ok {
					dev.Set("serial_number", nil)
				}
			}
		}
		if oldMinor < 5 {
			for _, it := range devicesList.Items {
				if dev, ok := it.(*pyval.Dict); ok {
					dev.Set("labels", pyval.NewList())
				}
			}
		}
		if oldMinor < 6 {
			for _, it := range devicesList.Items {
				if dev, ok := it.(*pyval.Dict); ok {
					dev.Set("primary_config_entry", nil)
				}
			}
		}
		if oldMinor < 7 {
			for _, it := range devicesList.Items {
				if dev, ok := it.(*pyval.Dict); ok {
					dev.Set("model_id", nil)
				}
			}
		}
		if oldMinor < 8 {
			for _, it := range devicesList.Items {
				if dev, ok := it.(*pyval.Dict); ok {
					dev.Set("created_at", migrationEpochISO)
					dev.Set("modified_at", migrationEpochISO)
				}
			}
			for _, it := range deletedList.Items {
				if dev, ok := it.(*pyval.Dict); ok {
					dev.Set("created_at", migrationEpochISO)
					dev.Set("modified_at", migrationEpochISO)
				}
			}
		}
		if oldMinor < 9 {
			buildSubMap := func(dev *pyval.Dict) {
				subMap := pyval.NewDict()
				if ces, ok := dev.GetStr("config_entries"); ok {
					if list, ok := ces.(*pyval.List); ok {
						for _, ce := range list.Items {
							if s, ok := ce.(string); ok {
								subMap.Set(s, pyval.NewList(nil))
							}
						}
					}
				}
				dev.Set("config_entries_subentries", subMap)
			}
			for _, it := range devicesList.Items {
				if dev, ok := it.(*pyval.Dict); ok {
					buildSubMap(dev)
				}
			}
			for _, it := range deletedList.Items {
				if dev, ok := it.(*pyval.Dict); ok {
					buildSubMap(dev)
				}
			}
		}
		if oldMinor < 10 {
			for _, it := range deletedList.Items {
				if dev, ok := it.(*pyval.Dict); ok {
					dev.Set("area_id", nil)
					dev.Set("disabled_by", nil)
					dev.Set("labels", pyval.NewList())
					dev.Set("name_by_user", nil)
				}
			}
		}
		if oldMinor < 11 {
			for _, it := range devicesList.Items {
				if dev, ok := it.(*pyval.Dict); ok {
					if c, ok := dev.GetStr("connections"); ok {
						dev.Set("connections", normalizeStoredConnections(c))
					}
				}
			}
			for _, it := range deletedList.Items {
				if dev, ok := it.(*pyval.Dict); ok {
					if c, ok := dev.GetStr("connections"); ok {
						dev.Set("connections", normalizeStoredConnections(c))
					}
				}
			}
		}
		if oldMinor < 12 {
			undef := oldMinor < 10
			for _, it := range deletedList.Items {
				if dev, ok := it.(*pyval.Dict); ok {
					dev.Set("disabled_by_undefined", undef)
				}
			}
		}

		// Version 3: split composite devices to single (config_entry_id, config_subentry_id).
		migratedAt := time.Now().UTC().Format("2006-01-02T15:04:05.999999+00:00")
		if r.Hass != nil {
			migratedAt = r.Hass.Now().UTC().Format("2006-01-02T15:04:05.999999+00:00")
		}
		newDevices := make([]any, 0, len(devicesList.Items))
		var activeSplits []*pyval.Dict
		for _, it := range devicesList.Items {
			dev, ok := it.(*pyval.Dict)
			if !ok {
				continue
			}
			pairs := extractConfigEntrySubentryPairs(dev)
			if len(pairs) == 0 {
				continue
			}
			if len(pairs) == 1 {
				dev.Set("config_entry_id", pairs[0].entryID)
				dev.Set("config_subentry_id", pairs[0].subentryID)
				dev.Set("composite_device_id", nil)
				dev.Set("composite_primary_config_entry", nil)
				dev.Set("split_at", nil)
				dev.Set("has_composite_identifiers", false)
				newDevices = append(newDevices, dev)
				continue
			}
			oldID, _ := dev.GetStr("id")
			compPrimary, _ := dev.GetStr("primary_config_entry")
			for _, p := range pairs {
				split, _ := deepCopyPyval(dev).(*pyval.Dict)
				if split == nil {
					continue
				}
				split.Set("id", randomUUIDHex())
				split.Set("config_entry_id", p.entryID)
				split.Set("config_subentry_id", p.subentryID)
				split.Set("primary_config_entry", p.entryID)
				split.Set("composite_device_id", oldID)
				split.Set("composite_primary_config_entry", compPrimary)
				split.Set("split_at", migratedAt)
				split.Set("has_composite_identifiers", true)
				newDevices = append(newDevices, split)
				activeSplits = append(activeSplits, split)
			}
		}
		for _, split := range activeSplits {
			ceID, _ := dictStr(split, "config_entry_id")
			if ce := r.configEntry(ceID); ce != nil {
				migrateDeviceDisabledBy(split, ce.DisabledBy != nil)
			}
		}

		newDeleted := make([]any, 0, len(deletedList.Items))
		for _, it := range deletedList.Items {
			dev, ok := it.(*pyval.Dict)
			if !ok {
				continue
			}
			pairs := extractConfigEntrySubentryPairs(dev)
			if len(pairs) <= 1 {
				var ceID, subID any
				if len(pairs) == 1 {
					ceID, subID = pairs[0].entryID, pairs[0].subentryID
				}
				dev.Set("config_entry_id", ceID)
				dev.Set("config_subentry_id", subID)
				dev.Set("domain", nil)
				newDeleted = append(newDeleted, dev)
				continue
			}
			for _, p := range pairs {
				split, _ := deepCopyPyval(dev).(*pyval.Dict)
				if split == nil {
					continue
				}
				split.Set("id", randomUUIDHex())
				split.Set("config_entry_id", p.entryID)
				split.Set("config_subentry_id", p.subentryID)
				split.Set("domain", nil)
				newDeleted = append(newDeleted, split)
			}
		}
		for _, it := range newDevices {
			if dev, ok := it.(*pyval.Dict); ok {
				dev.Delete("config_entries")
				dev.Delete("config_entries_subentries")
			}
		}
		for _, it := range newDeleted {
			if dev, ok := it.(*pyval.Dict); ok {
				dev.Delete("config_entries")
				dev.Delete("config_entries_subentries")
			}
		}
		devicesList = pyval.NewList(newDevices...)
		deletedList = pyval.NewList(newDeleted...)
		d.Set("devices", devicesList)
		d.Set("deleted_devices", deletedList)
	}

	if oldMajor < 3 || (oldMajor == 3 && oldMinor < 2) {
		deviceIDs := map[string]bool{}
		// compositeID -> ordered slice of (configEntryID, splitID)
		type splitEntry struct{ entryID, splitID string }
		compositeSplits := map[string][]splitEntry{}
		for _, it := range devicesList.Items {
			dev, ok := it.(*pyval.Dict)
			if !ok {
				continue
			}
			id, _ := dictStr(dev, "id")
			deviceIDs[id] = true
			if cid, ok := dictStr(dev, "composite_device_id"); ok && cid != "" {
				ceID, _ := dictStr(dev, "config_entry_id")
				compositeSplits[cid] = append(compositeSplits[cid], splitEntry{entryID: ceID, splitID: id})
			}
		}
		pickSplit := func(configEntryID string, splits []splitEntry) string {
			for _, sp := range splits {
				if sp.entryID == configEntryID {
					return sp.splitID
				}
			}
			if selfEntry := r.configEntry(configEntryID); selfEntry != nil {
				for _, sp := range splits {
					if other := r.configEntry(sp.entryID); other != nil && other.Domain == selfEntry.Domain {
						return sp.splitID
					}
				}
			}
			return splits[0].splitID
		}
		for _, it := range devicesList.Items {
			dev, ok := it.(*pyval.Dict)
			if !ok {
				continue
			}
			viaID, ok := dictStr(dev, "via_device_id")
			if !ok || viaID == "" || deviceIDs[viaID] {
				continue
			}
			if splits, ok := compositeSplits[viaID]; ok && len(splits) > 0 {
				ceID, _ := dictStr(dev, "config_entry_id")
				dev.Set("via_device_id", pickSplit(ceID, splits))
			} else {
				dev.Set("via_device_id", nil)
			}
		}
	}

	if oldMajor < 3 || (oldMajor == 3 && oldMinor < 3) {
		for _, it := range devicesList.Items {
			dev, ok := it.(*pyval.Dict)
			if !ok {
				continue
			}
			id, _ := dictStr(dev, "id")
			viaID, ok := dictStr(dev, "via_device_id")
			if ok && viaID == id {
				dev.Set("via_device_id", nil)
			}
		}
	}

	if oldMajor < 3 || (oldMajor == 3 && oldMinor < 4) {
		setDefault(d, "child_devices", pyval.NewList())
	}

	return d, nil
}

// stripPrefixFromEntityName is _async_strip_prefix_from_entity_name.
func stripPrefixFromEntityName(entityName, prefix string) (string, bool) {
	if entityName == "" || prefix == "" {
		return "", false
	}
	prefixLower := strings.ToLower(prefix)
	prefixRunes := []rune(prefixLower)
	entityRunes := []rune(entityName)
	if len(entityRunes) < len(prefixRunes) {
		// Still could match if casefolding expands; check full prefix.
		cand := strings.ToLower(entityName)
		if !strings.HasPrefix(cand, prefixLower) {
			return "", false
		}
	}
	candLen := min(len(entityRunes), len(prefixRunes))
	candidate := strings.ToLower(string(entityRunes[:candLen]))
	if !strings.HasPrefix(candidate, prefixLower) {
		return "", false
	}
	truePrefixLen := candLen
	prefixDiff := len([]rune(candidate)) - len(prefixRunes)
	for prefixDiff > 0 && truePrefixLen > 0 {
		truePrefixLen--
		prefixDiff -= len([]rune(strings.ToLower(string(entityRunes[truePrefixLen]))))
	}
	if prefixDiff < 0 {
		return "", false
	}
	rest := string(entityRunes[truePrefixLen:])
	newName := strings.TrimLeft(rest, " -:")
	if newName == "" {
		return "", true
	}
	if len(newName) == len(rest) {
		return "", false
	}
	firstWord, _, _ := strings.Cut(newName, " ")
	isLower := false
	for _, ru := range firstWord {
		if unicode.IsUpper(ru) {
			return newName, true
		}
		if unicode.IsLower(ru) {
			isLower = true
		}
	}
	if !isLower {
		return newName, true
	}
	nr := []rune(newName)
	nr[0] = unicode.ToUpper(nr[0])
	return string(nr), true
}

// migrateEntities is EntityRegistryStore._async_migrate_func (1.1 → 1.24).
func (r *Registries) migrateEntities(oldMajor, oldMinor int, oldData any) (any, error) {
	if oldMajor > entityVersion {
		return nil, &storage.UnsupportedVersionError{Key: EntityStorageKey, Found: oldMajor, Max: entityVersion}
	}
	d, ok := oldData.(*pyval.Dict)
	if !ok {
		return oldData, nil
	}
	entsRaw, _ := d.GetStr("entities")
	entities, _ := entsRaw.(*pyval.List)
	if entities == nil {
		entities = pyval.NewList()
		d.Set("entities", entities)
	}
	var deleted *pyval.List
	if delRaw, ok := d.GetStr("deleted_entities"); ok {
		deleted, _ = delRaw.(*pyval.List)
	}
	if oldMajor == 1 {
		if oldMinor < 2 {
			for _, it := range entities.Items {
				ent, ok := it.(*pyval.Dict)
				if !ok {
					continue
				}
				setDefault(ent, "area_id", nil)
				setDefault(ent, "capabilities", pyval.NewDict())
				setDefault(ent, "config_entry_id", nil)
				setDefault(ent, "device_class", nil)
				setDefault(ent, "device_id", nil)
				setDefault(ent, "disabled_by", nil)
				setDefault(ent, "entity_category", nil)
				setDefault(ent, "icon", nil)
				setDefault(ent, "name", nil)
				setDefault(ent, "original_icon", nil)
				setDefault(ent, "original_name", nil)
				setDefault(ent, "supported_features", int64(0))
				setDefault(ent, "unit_of_measurement", nil)
			}
		}
		if oldMinor < 3 {
			for _, it := range entities.Items {
				if ent, ok := it.(*pyval.Dict); ok {
					dc, _ := ent.GetStr("device_class")
					ent.Set("original_device_class", dc)
					ent.Set("device_class", nil)
				}
			}
		}
		if oldMinor < 4 {
			for _, it := range entities.Items {
				if ent, ok := it.(*pyval.Dict); ok {
					ent.Set("id", randomUUIDHex())
				}
			}
		}
		if oldMinor < 5 {
			for _, it := range entities.Items {
				if ent, ok := it.(*pyval.Dict); ok {
					ent.Set("options", pyval.NewDict())
				}
			}
		}
		if oldMinor < 6 {
			for _, it := range entities.Items {
				if ent, ok := it.(*pyval.Dict); ok {
					ent.Set("hidden_by", nil)
				}
			}
		}
		if oldMinor < 7 {
			for _, it := range entities.Items {
				if ent, ok := it.(*pyval.Dict); ok {
					ent.Set("has_entity_name", false)
				}
			}
		}
		if oldMinor < 8 {
			for _, it := range entities.Items {
				if ent, ok := it.(*pyval.Dict); ok {
					eid, _ := dictStr(ent, "entity_id")
					dom, _, _ := strings.Cut(eid, ".")
					if dom == "binary_sensor" || dom == "cover" {
						continue
					}
					ent.Set("device_class", nil)
				}
			}
		}
		if oldMinor < 9 {
			for _, it := range entities.Items {
				if ent, ok := it.(*pyval.Dict); ok {
					ent.Set("translation_key", nil)
				}
			}
		}
		if oldMinor < 10 {
			for _, it := range entities.Items {
				if ent, ok := it.(*pyval.Dict); ok {
					ent.Set("aliases", pyval.NewList())
				}
			}
		}
		if oldMinor < 11 {
			if deleted == nil {
				deleted = pyval.NewList()
			}
			d.Set("deleted_entities", deleted)
		}
		if deleted == nil {
			deleted = pyval.NewList()
		}
		if oldMinor < 12 {
			for _, it := range entities.Items {
				if ent, ok := it.(*pyval.Dict); ok {
					ent.Set("previous_unique_id", nil)
				}
			}
		}
		if oldMinor < 13 {
			for _, it := range entities.Items {
				if ent, ok := it.(*pyval.Dict); ok {
					ent.Set("labels", pyval.NewList())
				}
			}
		}
		if oldMinor < 14 {
			for _, it := range entities.Items {
				if ent, ok := it.(*pyval.Dict); ok {
					ent.Set("categories", pyval.NewDict())
				}
			}
		}
		if oldMinor < 15 {
			for _, it := range entities.Items {
				if ent, ok := it.(*pyval.Dict); ok {
					ent.Set("created_at", migrationEpochISO)
					ent.Set("modified_at", migrationEpochISO)
				}
			}
			for _, it := range deleted.Items {
				if ent, ok := it.(*pyval.Dict); ok {
					ent.Set("created_at", migrationEpochISO)
					ent.Set("modified_at", migrationEpochISO)
				}
			}
		}
		if oldMinor < 16 {
			for _, it := range entities.Items {
				if ent, ok := it.(*pyval.Dict); ok {
					ent.Set("config_subentry_id", nil)
				}
			}
			for _, it := range deleted.Items {
				if ent, ok := it.(*pyval.Dict); ok {
					ent.Set("config_subentry_id", nil)
				}
			}
		}
		if oldMinor < 17 {
			for _, it := range entities.Items {
				if ent, ok := it.(*pyval.Dict); ok {
					ent.Set("suggested_object_id", nil)
				}
			}
		}
		if oldMinor < 18 {
			for _, it := range deleted.Items {
				if ent, ok := it.(*pyval.Dict); ok {
					ent.Set("aliases", pyval.NewList())
					ent.Set("area_id", nil)
					ent.Set("categories", pyval.NewDict())
					ent.Set("device_class", nil)
					ent.Set("disabled_by", nil)
					ent.Set("hidden_by", nil)
					ent.Set("icon", nil)
					ent.Set("labels", pyval.NewList())
					ent.Set("name", nil)
					ent.Set("options", pyval.NewDict())
				}
			}
		}
		if oldMinor < 19 {
			undef := oldMinor < 18
			for _, it := range deleted.Items {
				if ent, ok := it.(*pyval.Dict); ok {
					ent.Set("disabled_by_undefined", undef)
					ent.Set("hidden_by_undefined", undef)
					ent.Set("options_undefined", undef)
				}
			}
		}
		if oldMinor < 20 {
			for _, it := range entities.Items {
				if ent, ok := it.(*pyval.Dict); ok {
					origName, _ := ent.GetStr("original_name")
					ent.Set("object_id_base", origName)
				}
			}
		}
		if oldMinor == 21 {
			for _, it := range entities.Items {
				ent, ok := it.(*pyval.Dict)
				if !ok {
					continue
				}
				oldName, _ := ent.GetStr("name")
				nameV2, _ := ent.GetStr("name_v2")
				ent.Delete("name_v2")
				if nameV2 != oldName {
					if devID, ok := dictStr(ent, "device_id"); ok && devID != "" && r.Devices != nil {
						if dev := r.Devices.Get(devID); dev != nil {
							devName := ""
							if dev.NameByUser != nil && *dev.NameByUser != "" {
								devName = *dev.NameByUser
							} else if dev.Name != nil {
								devName = *dev.Name
							}
							if devName != "" {
								if ns, ok := nameV2.(string); ok {
									nameV2 = devName + " " + ns
								}
							}
						}
					}
				}
				ent.Set("name", nameV2)
			}
		}
		if oldMinor < 22 {
			prependNil := func(ent *pyval.Dict) {
				items := []any{nil}
				if al, ok := ent.GetStr("aliases"); ok {
					if list, ok := al.(*pyval.List); ok {
						items = append(items, list.Items...)
					}
				}
				ent.Set("aliases_v2", pyval.NewList(items...))
			}
			for _, it := range entities.Items {
				if ent, ok := it.(*pyval.Dict); ok {
					prependNil(ent)
				}
			}
			for _, it := range deleted.Items {
				if ent, ok := it.(*pyval.Dict); ok {
					prependNil(ent)
				}
			}
		}
		if oldMinor < 23 {
			d.Set("settings", pyval.DictOf("entity_id_parts", nil))
		}
		if oldMinor < 24 {
			for _, it := range entities.Items {
				ent, ok := it.(*pyval.Dict)
				if !ok {
					continue
				}
				ent.Set("compat_name", nil)
				name, ok := dictStr(ent, "name")
				if !ok || name == "" {
					continue
				}
				devID, ok := dictStr(ent, "device_id")
				if !ok || devID == "" || r.Devices == nil {
					continue
				}
				dev := r.Devices.Get(devID)
				if dev == nil {
					continue
				}
				devName := ""
				if dev.NameByUser != nil && *dev.NameByUser != "" {
					devName = *dev.NameByUser
				} else if dev.Name != nil {
					devName = *dev.Name
				}
				if devName == "" {
					continue
				}
				areaID, _ := ent.GetStr("area_id")
				if areaID == nil {
					if stripped, matched := stripPrefixFromEntityName(name, devName); matched {
						ent.Set("name", stripped)
						continue
					}
				}
				ent.Set("compat_name", name)
				if optsRaw, ok := ent.GetStr("options"); ok {
					if opts, ok := optsRaw.(*pyval.Dict); ok {
						if convRaw, ok := opts.GetStr("conversation"); ok {
							if conv, ok := convRaw.(*pyval.Dict); ok {
								if expose, _ := conv.GetStr("should_expose"); pyval.Truthy(expose) {
									if alRaw, ok := ent.GetStr("aliases_v2"); ok {
										if al, ok := alRaw.(*pyval.List); ok && len(al.Items) > 0 && al.Items[0] == nil {
											al.Items[0] = name
										}
									}
								}
							}
						}
					}
				}
			}
			for _, it := range deleted.Items {
				if ent, ok := it.(*pyval.Dict); ok {
					ent.Set("name", nil)
				}
			}
		}
	}
	return d, nil
}
