package thread

import (
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/storage"
	"github.com/gonzalop/hago/internal/ulid"
)

const (
	storageKey          = "thread.datasets"
	storageVersionMajor = 1
	storageVersionMinor = 4
	saveDelay           = 10 * time.Second
	iso8601UTCFormat    = "2006-01-02T15:04:05.999999+00:00"
)

// DatasetAddResult is the outcome of adding a dataset to the store.
type DatasetAddResult string

const (
	// DatasetStored means the store now holds the added (or an equivalent) dataset.
	DatasetStored DatasetAddResult = "stored"
	// DatasetDiscarded means the store kept an existing same-or-newer dataset.
	DatasetDiscarded DatasetAddResult = "discarded"
)

var (
	// ErrDatasetPreferred is returned when trying to delete the preferred dataset.
	ErrDatasetPreferred = errors.New("attempt to remove preferred dataset")
	// ErrDatasetNotFound is returned when a dataset ID does not exist.
	ErrDatasetNotFound = errors.New("unknown dataset")
	// ErrInvalidDataset is returned when a dataset lacks extended PAN ID or active timestamp.
	ErrInvalidDataset = errors.New("invalid dataset: missing extended PAN ID or active timestamp")
	// ErrPreferredExtendedAddressRequired is returned when preferred_border_agent_id is set without preferred_extended_address.
	ErrPreferredExtendedAddressRequired = errors.New("preferred extended address is required when setting preferred border agent ID")
)

// DatasetEntry is one stored Thread Operational Dataset.
type DatasetEntry struct {
	ID                       string
	Created                  time.Time
	PreferredBorderAgentID   *string
	PreferredExtendedAddress *string
	Source                   string
	TLV                      string
	Dataset                  Dataset
}

func (e *DatasetEntry) clone() DatasetEntry {
	cp := *e
	if e.PreferredBorderAgentID != nil {
		s := *e.PreferredBorderAgentID
		cp.PreferredBorderAgentID = &s
	}
	if e.PreferredExtendedAddress != nil {
		s := *e.PreferredExtendedAddress
		cp.PreferredExtendedAddress = &s
	}
	return cp
}

func (e *DatasetEntry) toStorageDict() *pyval.Dict {
	return pyval.DictOf(
		"created", e.Created.UTC().Format(iso8601UTCFormat),
		"id", e.ID,
		"preferred_border_agent_id", optStr(e.PreferredBorderAgentID),
		"preferred_extended_address", optStr(e.PreferredExtendedAddress),
		"source", e.Source,
		"tlv", e.TLV,
	)
}

// DatasetStore persistently stores Thread Operational Datasets in
// .storage/thread.datasets (schema v1.4).
type DatasetStore struct {
	hass *core.Hass
	log  *slog.Logger

	store *storage.Store

	mu               sync.Mutex
	loaded           bool
	datasets         map[string]*DatasetEntry
	order            []string // insertion order of dataset IDs
	preferredDataset *string
}

// NewDatasetStore creates a DatasetStore backed by .storage/thread.datasets.
func NewDatasetStore(h *core.Hass, log *slog.Logger) *DatasetStore {
	if log == nil {
		log = slog.Default()
	}
	s := &DatasetStore{
		hass:     h,
		log:      log,
		datasets: map[string]*DatasetEntry{},
	}
	s.store = storage.New(h, storageVersionMajor, storageVersionMinor, storageKey, storage.Options{
		Migrate: s.migrate,
	})
	return s
}

// Load reads .storage/thread.datasets if not yet loaded.
func (s *DatasetStore) Load() error {
	s.mu.Lock()
	if s.loaded {
		s.mu.Unlock()
		return nil
	}
	s.mu.Unlock()

	raw, err := s.store.Load()
	if err != nil {
		return err
	}

	datasets := map[string]*DatasetEntry{}
	var order []string
	var preferred *string

	if d, ok := raw.(*pyval.Dict); ok && d != nil {
		if pref, ok := d.GetStr("preferred_dataset"); ok {
			if ps, ok := pref.(string); ok && ps != "" {
				preferred = &ps
			}
		}
		if listVal, ok := d.GetStr("datasets"); ok {
			if list, ok := listVal.(*pyval.List); ok {
				for _, item := range list.Items {
					entry, ok := parseStoredEntry(item)
					if !ok {
						continue
					}
					datasets[entry.ID] = entry
					order = append(order, entry.ID)
				}
			}
		}
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.loaded {
		s.datasets = datasets
		s.order = order
		s.preferredDataset = preferred
		s.loaded = true
	}
	return nil
}

func parseStoredEntry(item any) (*DatasetEntry, bool) {
	d, ok := item.(*pyval.Dict)
	if !ok {
		return nil, false
	}
	id, _ := dictStr(d, "id")
	source, _ := dictStr(d, "source")
	tlv, _ := dictStr(d, "tlv")
	if id == "" || tlv == "" {
		return nil, false
	}
	parsed, err := ParseTLV(tlv)
	if err != nil {
		return nil, false
	}
	createdStr, _ := dictStr(d, "created")
	created, err := time.Parse(time.RFC3339Nano, createdStr)
	if err != nil {
		created = time.Now().UTC()
	}
	return &DatasetEntry{
		ID:                       id,
		Created:                  created.UTC(),
		PreferredBorderAgentID:   dictOptStr(d, "preferred_border_agent_id"),
		PreferredExtendedAddress: dictOptStr(d, "preferred_extended_address"),
		Source:                   source,
		TLV:                      tlv,
		Dataset:                  parsed,
	}, true
}

func dictStr(d *pyval.Dict, key string) (string, bool) {
	v, ok := d.GetStr(key)
	if !ok {
		return "", false
	}
	s, ok := v.(string)
	return s, ok
}

func dictOptStr(d *pyval.Dict, key string) *string {
	s, ok := dictStr(d, key)
	if !ok {
		return nil
	}
	return &s
}

// migrate upgrades thread.datasets from v1.1..v1.3 to v1.4, matching HA's
// DatasetStoreStore._async_migrate_func.
func (s *DatasetStore) migrate(oldMajor, oldMinor int, oldData any) (any, error) {
	if oldMajor != 1 {
		return oldData, nil
	}
	d, ok := oldData.(*pyval.Dict)
	if !ok || d == nil {
		return oldData, nil
	}
	data := d
	if oldMinor < 2 {
		preferred := dictOptStr(d, "preferred_dataset")
		byExtPan := map[string]*DatasetEntry{}
		var extOrder []string
		if listVal, ok := d.GetStr("datasets"); ok {
			if list, ok := listVal.(*pyval.List); ok {
				for _, item := range list.Items {
					entry, ok := parseStoredEntry(item)
					if !ok {
						continue
					}
					entry.PreferredBorderAgentID = nil
					entry.PreferredExtendedAddress = nil
					_, _, hasTS := entry.Dataset.ActiveTimestamp()
					if entry.Dataset.ExtPanID() == "" || !hasTS {
						if preferred != nil && *preferred == entry.ID {
							preferred = nil
						}
						continue
					}
					extPan := entry.Dataset.ExtPanID()
					if existing, dup := byExtPan[extPan]; dup {
						if preferred != nil && existing.ID == *preferred {
							continue
						}
						oldSec, oldTicks, _ := existing.Dataset.ActiveTimestamp()
						newSec, newTicks, _ := entry.Dataset.ActiveTimestamp()
						if compareTimestamps(oldSec, oldTicks, newSec, newTicks) >= 0 {
							continue
						}
						byExtPan[extPan] = entry
					} else {
						byExtPan[extPan] = entry
						extOrder = append(extOrder, extPan)
					}
				}
			}
		}
		outList := pyval.NewList()
		for _, extPan := range extOrder {
			outList.Items = append(outList.Items, byExtPan[extPan].toStorageDict())
		}
		data = pyval.DictOf("preferred_dataset", optStr(preferred), "datasets", outList)
	}
	if oldMinor < 4 {
		if listVal, ok := data.GetStr("datasets"); ok {
			if list, ok := listVal.(*pyval.List); ok {
				for _, item := range list.Items {
					if ed, ok := item.(*pyval.Dict); ok {
						_ = ed.Set("preferred_border_agent_id", nil)
						_ = ed.Set("preferred_extended_address", nil)
					}
				}
			}
		}
	}
	return data, nil
}

// Add adds or updates a Thread dataset in the store.
func (s *DatasetStore) Add(
	source, tlv string,
	preferredBorderAgentID, preferredExtendedAddress *string,
) (DatasetAddResult, error) {
	dataset, err := ParseTLV(tlv)
	if err != nil {
		return "", err
	}
	newSec, newTicks, hasTS := dataset.ActiveTimestamp()
	extPanID := dataset.ExtPanID()
	if extPanID == "" || !hasTS {
		return "", ErrInvalidDataset
	}
	if preferredBorderAgentID != nil && preferredExtendedAddress == nil {
		return "", ErrPreferredExtendedAddressRequired
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	// Exact match already stored.
	for _, id := range s.order {
		entry := s.datasets[id]
		if entry.Dataset.Equal(dataset) {
			s.maybeUpdatePreferredBorderAgentLocked(entry, preferredBorderAgentID, preferredExtendedAddress)
			return DatasetStored, nil
		}
	}

	// Existing dataset with the same extended PAN ID.
	for _, id := range s.order {
		entry := s.datasets[id]
		if entry.Dataset.ExtPanID() != extPanID {
			continue
		}
		oldSec, oldTicks, _ := entry.Dataset.ActiveTimestamp()
		cmp := compareTimestamps(oldSec, oldTicks, newSec, newTicks)
		if cmp >= 0 {
			if cmp > 0 || !dataset.NormalizedEqual(entry.Dataset) {
				s.log.Warn("thread: discarding dataset with same extended PAN ID and same or older active timestamp",
					"ext_pan_id", extPanID)
				return DatasetDiscarded, nil
			}
		}
		entry.TLV = tlv
		entry.Dataset = dataset
		s.scheduleSaveLocked()
		s.maybeUpdatePreferredBorderAgentLocked(entry, preferredBorderAgentID, preferredExtendedAddress)
		return DatasetStored, nil
	}

	now := s.hass.Now().UTC()
	entry := &DatasetEntry{
		ID:                       ulid.At(now),
		Created:                  now,
		PreferredBorderAgentID:   cloneStrPtr(preferredBorderAgentID),
		PreferredExtendedAddress: cloneStrPtr(preferredExtendedAddress),
		Source:                   source,
		TLV:                      tlv,
		Dataset:                  dataset,
	}
	s.datasets[entry.ID] = entry
	s.order = append(s.order, entry.ID)
	s.scheduleSaveLocked()

	return DatasetStored, nil
}

func (s *DatasetStore) maybeUpdatePreferredBorderAgentLocked(
	entry *DatasetEntry,
	preferredBorderAgentID, preferredExtendedAddress *string,
) {
	if preferredExtendedAddress == nil || *preferredExtendedAddress == "" {
		return
	}
	if entry.PreferredExtendedAddress == nil ||
		(preferredBorderAgentID != nil &&
			entry.PreferredBorderAgentID != nil &&
			*preferredBorderAgentID == *entry.PreferredBorderAgentID &&
			*preferredExtendedAddress != *entry.PreferredExtendedAddress) {
		entry.PreferredBorderAgentID = cloneStrPtr(preferredBorderAgentID)
		entry.PreferredExtendedAddress = cloneStrPtr(preferredExtendedAddress)
		s.scheduleSaveLocked()
	}
}

// Delete removes a dataset by ID, failing if it is the preferred dataset or unknown.
func (s *DatasetStore) Delete(datasetID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.preferredDataset != nil && *s.preferredDataset == datasetID {
		return ErrDatasetPreferred
	}
	if _, ok := s.datasets[datasetID]; !ok {
		return fmt.Errorf("%w: '%s'", ErrDatasetNotFound, datasetID)
	}
	delete(s.datasets, datasetID)
	s.order = slices.DeleteFunc(s.order, func(id string) bool { return id == datasetID })
	s.scheduleSaveLocked()
	return nil
}

// Get returns a copy of the dataset entry with the given ID.
func (s *DatasetStore) Get(datasetID string) (DatasetEntry, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.datasets[datasetID]
	if !ok {
		return DatasetEntry{}, false
	}
	return e.clone(), true
}

// List returns copies of all stored datasets in insertion order plus the
// preferred dataset ID (nil if none).
func (s *DatasetStore) List() ([]DatasetEntry, *string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]DatasetEntry, 0, len(s.order))
	for _, id := range s.order {
		if e, ok := s.datasets[id]; ok {
			out = append(out, e.clone())
		}
	}
	return out, cloneStrPtr(s.preferredDataset)
}

// PreferredDatasetTLV returns the TLV string of the preferred dataset, if set.
func (s *DatasetStore) PreferredDatasetTLV() (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.preferredDataset == nil {
		return "", false
	}
	e, ok := s.datasets[*s.preferredDataset]
	if !ok {
		return "", false
	}
	return e.TLV, true
}

// SetPreferredDataset marks datasetID as the preferred dataset.
func (s *DatasetStore) SetPreferredDataset(datasetID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.datasets[datasetID]; !ok {
		return ErrDatasetNotFound
	}
	id := datasetID
	s.preferredDataset = &id
	s.scheduleSaveLocked()
	return nil
}

// SetPreferredBorderAgent updates the preferred border agent ID and extended
// address on an existing dataset.
func (s *DatasetStore) SetPreferredBorderAgent(datasetID string, borderAgentID *string, extendedAddress string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.datasets[datasetID]
	if !ok {
		return ErrDatasetNotFound
	}
	e.PreferredBorderAgentID = cloneStrPtr(borderAgentID)
	ext := extendedAddress
	e.PreferredExtendedAddress = &ext
	s.scheduleSaveLocked()
	return nil
}

func (s *DatasetStore) scheduleSaveLocked() {
	s.store.DelaySave(s.dataToSave, saveDelay)
}

func (s *DatasetStore) dataToSave() any {
	s.mu.Lock()
	defer s.mu.Unlock()
	list := pyval.NewList()
	for _, id := range s.order {
		if e, ok := s.datasets[id]; ok {
			list.Items = append(list.Items, e.toStorageDict())
		}
	}
	return pyval.DictOf(
		"datasets", list,
		"preferred_dataset", optStr(s.preferredDataset),
	)
}

func cloneStrPtr(p *string) *string {
	if p == nil {
		return nil
	}
	s := *p
	return &s
}
