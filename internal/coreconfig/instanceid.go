package coreconfig

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/storage"
)

// InstanceIDKey is the storage key of the instance id (helpers.instance_id).
const InstanceIDKey = "core.uuid"

// InstanceID returns the instance's unique id from .storage/core.uuid,
// migrating a legacy <config>/.uuid file if present or creating a random
// uuid4 hex the first time.
func InstanceID(h *core.Hass) (string, error) {
	store := storage.New(h, 1, 1, InstanceIDKey, storage.Options{Private: true})
	data, err := store.Load()
	if err != nil {
		return "", err
	}
	if d, ok := data.(*pyval.Dict); ok && d.Len() > 0 {
		v, _ := d.GetStr("uuid")
		id, ok := v.(string)
		if !ok {
			return "", &storage.CorruptError{Key: InstanceIDKey, Path: store.Path(), Err: errors.New("missing uuid")}
		}
		return id, nil
	}
	// Migrate legacy <config>/.uuid if present (helpers/instance_id.py).
	legacyPath := filepath.Join(h.ConfigDir, ".uuid")
	if raw, err := os.ReadFile(legacyPath); err == nil {
		if v, err := pyval.FromJSON(raw); err == nil {
			if d, ok := v.(*pyval.Dict); ok {
				if id, ok := d.GetStr("uuid"); ok {
					if s, ok := id.(string); ok && s != "" {
						if err := store.Save(pyval.DictOf("uuid", s)); err != nil {
							return "", err
						}
						_ = os.Remove(legacyPath)
						return s, nil
					}
				}
			}
		}
	}
	id := newUUID4Hex()
	return id, store.Save(pyval.DictOf("uuid", id))
}

func newUUID4Hex() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return hex.EncodeToString(b[:])
}
