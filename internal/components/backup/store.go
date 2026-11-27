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
			Private: true,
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
