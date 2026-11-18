package main

import (
	"bytes"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"

	"github.com/gonzalop/hago/internal/auth"
	"github.com/gonzalop/hago/internal/compat"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/coreconfig"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
	"github.com/gonzalop/hago/internal/storage"
)

// checkedKeys are the .storage files hago owns so far.
var checkedKeys = []string{
	registry.AreaStorageKey, registry.FloorStorageKey, registry.LabelStorageKey,
	registry.CategoryStorageKey, registry.DeviceStorageKey, registry.EntityStorageKey,
	registry.IssueStorageKey, entity.RestoreStorageKey, coreconfig.StorageKey, coreconfig.InstanceIDKey,
	auth.StorageKey, auth.HassProviderStorageKey,
}

// runCheck loads the .storage files hago owns from configDir (written by
// Home Assistant or hago) and writes them back into a scratch copy; every
// file must load without error or migration and be rewritten byte for
// byte. configDir is never modified.
func runCheck(configDir string) error {
	tmp, err := os.MkdirTemp("", "hago-check-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(tmp) }()
	src := filepath.Join(configDir, storage.Dir)
	dst := filepath.Join(tmp, storage.Dir)
	if err := os.MkdirAll(dst, 0o755); err != nil {
		return err
	}
	var present []string
	for _, k := range checkedKeys {
		b, err := os.ReadFile(filepath.Join(src, k))
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(dst, k), b, 0o644); err != nil {
			return err
		}
		present = append(present, k)
	}

	// Any warning or error while loading fails the check.
	var logs bytes.Buffer
	log := slog.New(slog.NewTextHandler(io.MultiWriter(&logs, os.Stderr), &slog.HandlerOptions{Level: slog.LevelWarn}))
	h := core.New(core.Options{ConfigDir: tmp, Log: log})
	reg := registry.New(h, registry.Options{HAVersion: compat.HAVersion})
	if err := reg.Load(); err != nil {
		return err
	}
	cfg := coreconfig.New(h, coreconfig.Options{Issues: reg.Issues})
	if err := cfg.Load(); err != nil {
		return err
	}
	if slices.Contains(present, coreconfig.StorageKey) {
		if err := cfg.Save(); err != nil {
			return err
		}
	}
	if slices.Contains(present, coreconfig.InstanceIDKey) {
		if _, err := coreconfig.InstanceID(h); err != nil {
			return err
		}
	}
	m := entity.NewManager(h, reg, entity.Options{Log: log})
	if err := m.LoadRestoreState(false); err != nil {
		return err
	}
	am, err := auth.New(h, auth.Options{Lookup: auth.RegistryLookup(reg)})
	if err != nil {
		return err
	}
	if err := am.Store().Flush(); err != nil {
		return err
	}
	if slices.Contains(present, auth.HassProviderStorageKey) {
		hp, err := auth.HassProviderOf(am)
		if err != nil {
			return err
		}
		if err := hp.Save(); err != nil {
			return err
		}
	}
	reg.SaveAll()
	if err := reg.Flush(); err != nil {
		return err
	}
	m.DumpStates()

	failed := logs.Len() > 0
	for _, k := range present {
		want, _ := os.ReadFile(filepath.Join(src, k))
		got, err := os.ReadFile(filepath.Join(dst, k))
		if err != nil {
			return err
		}
		if bytes.Equal(got, want) {
			fmt.Printf("ok    %s\n", k)
			continue
		}
		// A dump without live entities lists the saved states indexed by
		// registry id first (as HA does), so only the records must match.
		if k == entity.RestoreStorageKey && sameRecords(got, want) {
			fmt.Printf("ok    %s (same records, reordered as HA's dump would)\n", k)
			continue
		}
		failed = true
		i := 0
		for i < len(got) && i < len(want) && got[i] == want[i] {
			i++
		}
		lo := max(0, i-80)
		fmt.Printf("DIFF  %s at byte %d\n  hago: %q\n  file: %q\n", k, i, got[lo:min(len(got), i+80)], want[lo:min(len(want), i+80)])
	}
	if failed {
		return fmt.Errorf("check failed")
	}
	return nil
}

// sameRecords reports whether two storage files hold the same list items,
// in any order, each encoded identically.
func sameRecords(a, b []byte) bool {
	ia, oka := listItems(a)
	ib, okb := listItems(b)
	if !oka || !okb || len(ia) != len(ib) {
		return false
	}
	slices.Sort(ia)
	slices.Sort(ib)
	return slices.Equal(ia, ib)
}

func listItems(raw []byte) ([]string, bool) {
	data, _, err := storage.Decode(raw, entity.RestoreStorageKey, 1, 1)
	l, ok := data.(*pyval.List)
	if err != nil || !ok {
		return nil, false
	}
	out := make([]string, len(l.Items))
	for i, it := range l.Items {
		b, err := pyval.Orjson(it)
		if err != nil {
			return nil, false
		}
		out[i] = string(b)
	}
	return out, true
}
