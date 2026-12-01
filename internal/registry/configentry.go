package registry

import (
	"slices"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
)

// ConfigEntryDisabledByChanged is device_registry's
// async_config_entry_disabled_by_changed: the devices of an entry that was
// disabled are disabled by config_entry (unless already disabled); when it
// is enabled again, those are enabled.
func (dr *DeviceRegistry) ConfigEntryDisabledByChanged(entry *ConfigEntry) {
	for _, d := range dr.ForConfigEntry(entry.EntryID) {
		var to *string
		switch {
		case entry.DisabledBy == nil:
			if d.DisabledBy == nil || *d.DisabledBy != DeviceDisabledConfigEntry {
				continue
			}
		case d.Disabled():
			continue
		default:
			to = new(DeviceDisabledConfigEntry)
		}
		if d.IsChild() {
			_, _ = dr.UpdateChildDevice(d.ID, ChildDeviceUpdate{DisabledBy: Set(to)})
		} else {
			_, _ = dr.UpdateDevice(d.ID, DeviceUpdate{DisabledBy: Set(to)})
		}
	}
}

// ConfigEntryDisabledByChanged is entity_registry's
// async_config_entry_disabled_by_changed: disabled_by of the entry's
// entities is derived again.
func (er *EntityRegistry) ConfigEntryDisabledByChanged(entry *ConfigEntry) {
	for _, e := range er.ForConfigEntry(entry.EntryID) {
		if !isDerivedDisabledBy(e.DisabledBy) {
			continue
		}
		to := derivedDisabledBy(entry, er.device(e.DeviceID))
		if pyval.PtrEqual(to, e.DisabledBy) {
			continue
		}
		_, _ = er.UpdateEntity(e.EntityID, EntityUpdate{DisabledBy: Set(to)})
	}
}

// ConfigEntryDisabledByChanged fires an update event for each issue of the
// entry (listings hide the issues of disabled entries).
func (ir *IssueRegistry) ConfigEntryDisabledByChanged(configEntryID string) {
	for _, e := range ir.List() {
		if pyval.PtrEqual(e.ConfigEntryID, &configEntryID) {
			ir.r.fire(EventIssueRegistryUpdated, "action", "update", "domain", e.Domain, "issue_id", e.IssueID)
		}
	}
}

// ClearConfigSubentry removes the devices of a removed subentry and
// orphans its deleted devices.
func (dr *DeviceRegistry) ClearConfigSubentry(configEntryID, subentryID string, domain *string) {
	if domain == nil {
		if ce := dr.r.configEntry(configEntryID); ce != nil {
			domain = &ce.Domain
		}
	}
	for _, d := range dr.ForConfigEntry(configEntryID) {
		if pyval.PtrEqual(d.ConfigSubentryID, &subentryID) && dr.Get(d.ID) != nil {
			_ = dr.RemoveDevice(d.ID)
		}
	}
	now := core.Timestamp(dr.r.now())
	dr.mu.Lock()
	changed := false
	for _, id := range slices.Clone(dr.deletedOrder) {
		if d := dr.deleted[id]; d != nil && pyval.PtrEqual(d.ConfigEntryID, &configEntryID) && pyval.PtrEqual(d.ConfigSubentryID, &subentryID) {
			dr.orphanDeletedLocked(id, domain, now)
			changed = true
		}
	}
	dr.mu.Unlock()
	if changed {
		dr.scheduleSave()
	}
}

// ClearConfigSubentry removes the entities of a removed subentry and
// orphans its deleted entities.
func (er *EntityRegistry) ClearConfigSubentry(configEntryID, subentryID string) {
	for _, e := range er.ForConfigEntry(configEntryID) {
		if pyval.PtrEqual(e.ConfigSubentryID, &subentryID) {
			er.Remove(e.EntityID)
		}
	}
	now := core.Timestamp(er.r.now())
	er.editDeleted(func(d *DeletedEntityEntry) bool {
		if !pyval.PtrEqual(d.ConfigSubentryID, &subentryID) {
			return false
		}
		d.OrphanedTimestamp, d.ConfigEntryID, d.ConfigSubentryID = now, nil, nil
		return true
	})
}

// ClearConfigSubentry deletes the issues linked to a config subentry.
func (ir *IssueRegistry) ClearConfigSubentry(configEntryID, subentryID string) {
	for _, e := range ir.List() {
		if pyval.PtrEqual(e.ConfigEntryID, &configEntryID) && pyval.PtrEqual(e.ConfigSubentryID, &subentryID) {
			ir.Delete(e.Domain, e.IssueID)
		}
	}
}
