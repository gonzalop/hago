package backup

import (
	"encoding/json"
	"slices"
	"sync"
	"time"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/storage"
)

const storeDelaySave = 30 * time.Second

// KnownBackups tracks failed addons/agents/folders per backup ID, persisted in
// .storage/backup.
type KnownBackups struct {
	mu   sync.RWMutex
	byID map[string]KnownBackup
	// order is byID's keys in insertion order (the Python dict's), which
	// is the order they are stored in.
	order []string
	save  func()
}

// NewKnownBackups creates an empty KnownBackups registry.
func NewKnownBackups(save func()) *KnownBackups {
	return &KnownBackups{
		byID: map[string]KnownBackup{},
		save: save,
	}
}

// Load populates KnownBackups from storage.
func (k *KnownBackups) Load(list []KnownBackup) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.byID = make(map[string]KnownBackup, len(list))
	k.order = nil
	for _, kb := range list {
		k.put(kb)
	}
}

// put sets kb, keeping the position of an id already present. Callers hold
// k.mu.
func (k *KnownBackups) put(kb KnownBackup) {
	if _, ok := k.byID[kb.BackupID]; !ok {
		k.order = append(k.order, kb.BackupID)
	}
	k.byID[kb.BackupID] = cloneKnownBackup(kb)
}

// List returns all KnownBackups in insertion order.
func (k *KnownBackups) List() []KnownBackup {
	k.mu.RLock()
	defer k.mu.RUnlock()
	out := make([]KnownBackup, 0, len(k.order))
	for _, id := range k.order {
		out = append(out, cloneKnownBackup(k.byID[id]))
	}
	return out
}

// Get returns a copy of KnownBackup if present.
func (k *KnownBackups) Get(backupID string) (KnownBackup, bool) {
	k.mu.RLock()
	defer k.mu.RUnlock()
	kb, ok := k.byID[backupID]
	if !ok {
		return KnownBackup{}, false
	}
	return cloneKnownBackup(kb), true
}

// Add records metadata for a completed backup and schedules save.
func (k *KnownBackups) Add(kb KnownBackup) {
	k.mu.Lock()
	k.put(kb)
	k.mu.Unlock()
	if k.save != nil {
		k.save()
	}
}

// Remove deletes backupID from known backups and schedules save.
func (k *KnownBackups) Remove(backupID string) {
	k.mu.Lock()
	_, exists := k.byID[backupID]
	if exists {
		delete(k.byID, backupID)
		k.order = slices.DeleteFunc(k.order, func(id string) bool { return id == backupID })
	}
	k.mu.Unlock()
	if exists && k.save != nil {
		k.save()
	}
}

func cloneKnownBackup(kb KnownBackup) KnownBackup {
	out := KnownBackup{
		BackupID:       kb.BackupID,
		FailedAddons:   append([]AddonInfo{}, kb.FailedAddons...),
		FailedAgentIDs: append([]string{}, kb.FailedAgentIDs...),
		FailedFolders:  append([]Folder{}, kb.FailedFolders...),
	}
	if out.FailedAddons == nil {
		out.FailedAddons = []AddonInfo{}
	}
	if out.FailedAgentIDs == nil {
		out.FailedAgentIDs = []string{}
	}
	if out.FailedFolders == nil {
		out.FailedFolders = []Folder{}
	}
	return out
}

// Store wraps internal/storage.Store for private .storage/backup
// persistence (version 1.9, mode 0600).
type Store struct {
	store  *storage.Store
	config *ConfigManager
	known  *KnownBackups
}

// NewStore initializes a private .storage/backup store bound to cfg and known.
func NewStore(hass *core.Hass) (*Store, *ConfigManager, *KnownBackups) {
	bs := &Store{}
	saveFn := func() {
		bs.DelaySave()
	}
	bs.config = NewConfigManager(saveFn)
	bs.known = NewKnownBackups(saveFn)
	if hass != nil {
		bs.store = storage.New(hass, StorageVersion, StorageMinorVersion, StorageKey, storage.Options{
			Private:            true,
			Migrate:            migrateBackupStore,
			MaxReadableVersion: 2,
		})
	}
	return bs, bs.config, bs.known
}

// Load reads .storage/backup (if present) and populates config and known backups.
func (s *Store) Load() error {
	if s.store == nil {
		return nil
	}
	raw, err := s.store.Load()
	if err != nil {
		return err
	}
	if raw == nil {
		return nil
	}
	b, err := pyval.Orjson(raw)
	if err != nil {
		return err
	}
	var data StoredBackupData
	if err := json.Unmarshal(b, &data); err != nil {
		return err
	}
	s.known.Load(data.Backups)
	s.config.Load(data.Config)
	return nil
}

// DelaySave schedules a coalesced delayed save to .storage/backup.
func (s *Store) DelaySave() {
	if s.store == nil {
		return
	}
	s.store.DelaySave(func() any {
		return s.snapshotPyval()
	}, storeDelaySave)
}

// SaveNow flushes current backup config and known backups immediately.
func (s *Store) SaveNow() error {
	if s.store == nil {
		return nil
	}
	return s.store.Save(s.snapshotPyval())
}

func (s *Store) snapshotPyval() any {
	snap := StoredBackupData{
		Backups: s.known.List(),
		Config:  s.config.Data(),
	}
	b, err := json.Marshal(snap)
	if err != nil {
		return pyval.NewDict()
	}
	v, err := pyval.FromJSON(b)
	if err != nil {
		return pyval.NewDict()
	}
	return v
}

// migrateBackupStore is _BackupStore._async_migrate_func (1.1 → 1.9, max readable 2).
func migrateBackupStore(oldMajor, oldMinor int, oldData any) (any, error) {
	if oldMajor > 2 {
		return nil, &storage.UnsupportedVersionError{Key: StorageKey, Found: oldMajor, Max: 2}
	}
	d, ok := oldData.(*pyval.Dict)
	if !ok {
		return oldData, nil
	}
	if oldMajor == 1 {
		cfgRaw, _ := d.GetStr("config")
		cfg, _ := cfgRaw.(*pyval.Dict)
		if oldMinor < 3 && cfg != nil {
			_ = cfg.Set("agents", pyval.NewDict())
			if schedRaw, ok := cfg.GetStr("schedule"); ok {
				if sched, ok := schedRaw.(*pyval.Dict); ok {
					_ = sched.Set("time", nil)
					state, _ := sched.GetStr("state")
					if st, ok := state.(string); ok && (st == "daily" || st == "never") {
						_ = sched.Set("days", pyval.NewList())
						_ = sched.Set("recurrence", st)
					} else {
						_ = sched.Set("days", pyval.NewList(state))
						_ = sched.Set("recurrence", "custom_days")
					}
				}
			}
		}
		if oldMinor < 4 && cfg != nil {
			if retRaw, ok := cfg.GetStr("retention"); ok {
				if ret, ok := retRaw.(*pyval.Dict); ok {
					if c, ok := ret.GetStr("copies"); ok && c == int64(0) {
						_ = ret.Set("copies", nil)
					}
					if days, ok := ret.GetStr("days"); ok && days == int64(0) {
						_ = ret.Set("days", nil)
					}
				}
			}
		}
		if oldMinor < 5 && cfg != nil {
			configured := false
			if cbRaw, ok := cfg.GetStr("create_backup"); ok {
				if cb, ok := cbRaw.(*pyval.Dict); ok {
					if pw, ok := cb.GetStr("password"); ok && pw != nil {
						configured = true
					}
				}
			}
			_ = cfg.Set("automatic_backups_configured", configured)
		}
		if oldMinor < 6 && cfg != nil {
			if agentsRaw, ok := cfg.GetStr("agents"); ok {
				if agents, ok := agentsRaw.(*pyval.Dict); ok {
					for _, av := range agents.Values() {
						if ad, ok := av.(*pyval.Dict); ok {
							_ = ad.Set("retention", nil)
						}
					}
				}
			}
		}
		if oldMinor < 7 {
			if bRaw, ok := d.GetStr("backups"); ok {
				if bl, ok := bRaw.(*pyval.List); ok {
					for _, it := range bl.Items {
						if b, ok := it.(*pyval.Dict); ok {
							_ = b.Set("failed_addons", pyval.NewList())
							_ = b.Set("failed_folders", pyval.NewList())
						}
					}
				}
			}
		}
		// 1.8 bumped minor to force rewrite with 0600 permissions.
		if oldMinor < 9 && cfg != nil {
			_ = cfg.Set("last_completed_automatic_backup_size", nil)
		}
	}
	return d, nil
}
