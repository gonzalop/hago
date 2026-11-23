// Package esphome implements the ESPHome integration for Home Assistant.
package esphome

import (
	"encoding/base64"
	"strings"
	"sync"

	"github.com/gonzalop/hago/internal/components/esphome/api"
	"github.com/gonzalop/hago/internal/components/esphome/api/pb"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/storage"
	"google.golang.org/protobuf/proto"
)

const (
	encryptionKeyStorageVersion = 1
	encryptionKeyStorageKey     = "esphome.encryption_keys"

	entryStorageVersion = 1
	entryStoragePrefix  = "esphome."
)

// FormatMAC normalizes a MAC address to lowercase colon-separated form
// (e.g. "aa:bb:cc:dd:ee:ff"), matching HA's format_mac.
func FormatMAC(mac string) string {
	clean := strings.ToLower(strings.NewReplacer(":", "", "-", "", ".", "").Replace(strings.TrimSpace(mac)))
	if len(clean) != 12 {
		return strings.ToLower(strings.TrimSpace(mac))
	}
	var b strings.Builder
	b.Grow(17)
	for i := 0; i < 12; i += 2 {
		if i > 0 {
			b.WriteByte(':')
		}
		b.WriteString(clean[i : i+2])
	}
	return b.String()
}

// EncryptionKeyStorage persists auto-generated/repaired Noise PSKs keyed by
// lowercase MAC address in .storage/esphome.encryption_keys.
type EncryptionKeyStorage struct {
	store *storage.Store

	mu     sync.Mutex
	loaded bool
	keys   map[string]string
}

// NewEncryptionKeyStorage creates an EncryptionKeyStorage backed by store.
func NewEncryptionKeyStorage(h *core.Hass, opts storage.Options) *EncryptionKeyStorage {
	return &EncryptionKeyStorage{
		store: storage.New(h, encryptionKeyStorageVersion, 1, encryptionKeyStorageKey, opts),
		keys:  map[string]string{},
	}
}

func (s *EncryptionKeyStorage) loadLocked() error {
	if s.loaded {
		return nil
	}
	raw, err := s.store.Load()
	if err != nil {
		return err
	}
	s.loaded = true
	if raw == nil {
		return nil
	}
	d, ok := raw.(*pyval.Dict)
	if !ok {
		return nil
	}
	kv, ok := d.GetStr("keys")
	if !ok {
		return nil
	}
	kd, ok := kv.(*pyval.Dict)
	if !ok {
		return nil
	}
	for i := range kd.Len() {
		k, v := kd.At(i)
		ks, _ := k.(string)
		vs, _ := v.(string)
		if ks != "" {
			s.keys[strings.ToLower(ks)] = vs
		}
	}
	return nil
}

func (s *EncryptionKeyStorage) saveLocked() error {
	kd := pyval.NewDict()
	for k, v := range s.keys {
		_ = kd.Set(k, v)
	}
	return s.store.Save(pyval.DictOf("keys", kd))
}

// GetKey returns the stored Noise PSK for mac, or "" if none is stored.
func (s *EncryptionKeyStorage) GetKey(mac string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.loadLocked(); err != nil {
		return "", err
	}
	return s.keys[strings.ToLower(mac)], nil
}

// StoreKey saves a Noise PSK for mac.
func (s *EncryptionKeyStorage) StoreKey(mac, key string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.loadLocked(); err != nil {
		return err
	}
	s.keys[strings.ToLower(mac)] = key
	return s.saveLocked()
}

// RemoveKey deletes any stored Noise PSK for mac.
func (s *EncryptionKeyStorage) RemoveKey(mac string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.loadLocked(); err != nil {
		return err
	}
	lm := strings.ToLower(mac)
	if _, ok := s.keys[lm]; !ok {
		return nil
	}
	delete(s.keys, lm)
	return s.saveLocked()
}

func encodeMsg(msg proto.Message) (*pyval.Dict, error) {
	id, payload, err := api.EncodeMessage(msg)
	if err != nil {
		return nil, err
	}
	return pyval.DictOf(
		"type_id", int64(id),
		"data", base64.StdEncoding.EncodeToString(payload),
	), nil
}

func decodeMsg(v any) (proto.Message, error) {
	d, ok := v.(*pyval.Dict)
	if !ok {
		return nil, nil
	}
	rawID, _ := d.GetStr("type_id")
	var id uint16
	switch n := rawID.(type) {
	case int64:
		id = uint16(n)
	case float64:
		id = uint16(n)
	}
	dataStr := strFromDict(d, "data")
	payload, err := base64.StdEncoding.DecodeString(dataStr)
	if err != nil {
		return nil, err
	}
	return api.DecodeMessage(id, payload)
}

// EntrySnapshot is the cached device/entity/service/state data persisted in
// .storage/esphome.<entry_id> for offline/deep-sleep boot.
type EntrySnapshot struct {
	DeviceInfo         *pb.DeviceInfoResponse
	APIVersion         api.Version
	Entities           []proto.Message
	Services           []*pb.ListEntitiesServicesResponse
	States             []proto.Message
	ExpectedDisconnect bool
}

// EntryStore persists per-entry cached metadata in .storage/esphome.<entry_id>.
type EntryStore struct {
	store *storage.Store
}

// NewEntryStore creates an EntryStore for entryID.
func NewEntryStore(h *core.Hass, entryID string, opts storage.Options) *EntryStore {
	return &EntryStore{
		store: storage.New(h, entryStorageVersion, 1, entryStoragePrefix+entryID, opts),
	}
}

// Load reads the cached snapshot from disk. Returns nil if no store exists yet.
func (s *EntryStore) Load() (*EntrySnapshot, error) {
	raw, err := s.store.Load()
	if err != nil || raw == nil {
		return nil, err
	}
	d, ok := raw.(*pyval.Dict)
	if !ok {
		return nil, nil
	}
	snap := &EntrySnapshot{}
	if diRaw, ok := d.GetStr("device_info"); ok && diRaw != nil {
		msg, err := decodeMsg(diRaw)
		if err != nil {
			return nil, err
		}
		if di, ok := msg.(*pb.DeviceInfoResponse); ok {
			snap.DeviceInfo = di
		}
	}
	if entsRaw, ok := d.GetStr("entities"); ok {
		if l, ok := entsRaw.(*pyval.List); ok {
			for _, item := range l.Items {
				msg, err := decodeMsg(item)
				if err != nil {
					return nil, err
				}
				if msg != nil {
					snap.Entities = append(snap.Entities, msg)
				}
			}
		}
	}
	if svcsRaw, ok := d.GetStr("services"); ok {
		if l, ok := svcsRaw.(*pyval.List); ok {
			for _, item := range l.Items {
				msg, err := decodeMsg(item)
				if err != nil {
					return nil, err
				}
				if svc, ok := msg.(*pb.ListEntitiesServicesResponse); ok {
					snap.Services = append(snap.Services, svc)
				}
			}
		}
	}
	if statesRaw, ok := d.GetStr("states"); ok {
		if l, ok := statesRaw.(*pyval.List); ok {
			for _, item := range l.Items {
				msg, err := decodeMsg(item)
				if err != nil {
					return nil, err
				}
				if msg != nil {
					snap.States = append(snap.States, msg)
				}
			}
		}
	}
	if avRaw, ok := d.GetStr("api_version"); ok {
		if avDict, ok := avRaw.(*pyval.Dict); ok {
			snap.APIVersion = api.Version{
				Major: uint32(intFromDict(avDict, "major", 0)),
				Minor: uint32(intFromDict(avDict, "minor", 0)),
			}
		}
	}
	if ed, ok := d.GetStr("expected_disconnect"); ok {
		snap.ExpectedDisconnect, _ = ed.(bool)
	}
	return snap, nil
}

// Save writes snap to disk immediately.
func (s *EntryStore) Save(snap *EntrySnapshot) error {
	if snap == nil {
		return nil
	}
	doc := pyval.NewDict()
	if snap.DeviceInfo != nil {
		em, err := encodeMsg(snap.DeviceInfo)
		if err != nil {
			return err
		}
		_ = doc.Set("device_info", em)
	}
	if len(snap.Entities) > 0 {
		items := make([]any, 0, len(snap.Entities))
		for _, ent := range snap.Entities {
			em, err := encodeMsg(ent)
			if err != nil {
				return err
			}
			items = append(items, em)
		}
		_ = doc.Set("entities", pyval.NewList(items...))
	}
	if len(snap.Services) > 0 {
		items := make([]any, 0, len(snap.Services))
		for _, svc := range snap.Services {
			em, err := encodeMsg(svc)
			if err != nil {
				return err
			}
			items = append(items, em)
		}
		_ = doc.Set("services", pyval.NewList(items...))
	}
	if len(snap.States) > 0 {
		items := make([]any, 0, len(snap.States))
		for _, st := range snap.States {
			em, err := encodeMsg(st)
			if err != nil {
				return err
			}
			items = append(items, em)
		}
		_ = doc.Set("states", pyval.NewList(items...))
	}
	if snap.APIVersion.Major != 0 || snap.APIVersion.Minor != 0 {
		_ = doc.Set("api_version", pyval.DictOf(
			"major", int64(snap.APIVersion.Major),
			"minor", int64(snap.APIVersion.Minor),
		))
	}
	if snap.ExpectedDisconnect {
		_ = doc.Set("expected_disconnect", true)
	}
	return s.store.Save(doc)
}

// Remove deletes the entry's storage file.
func (s *EntryStore) Remove() error {
	return s.store.Remove()
}
