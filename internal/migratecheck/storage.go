package migratecheck

import (
	"bytes"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/gonzalop/hago/internal/auth"
	"github.com/gonzalop/hago/internal/compat"
	"github.com/gonzalop/hago/internal/configentries"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/coreconfig"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
	"github.com/gonzalop/hago/internal/storage"
)

// Storage file check statuses.
const (
	StorageOK      = "ok"
	StorageDiff    = "diff"
	StorageError   = "error"
	StorageIgnored = "ignored"
)

// StorageReport summarizes .storage/* round-trip cleanliness.
type StorageReport struct {
	HAVersionOK bool          `json:"ha_version_ok"`
	Counts      StorageCounts `json:"counts"`
	Files       []StorageFile `json:"files,omitempty"`
}

// StorageCounts counts .storage files by status.
type StorageCounts struct {
	OK      int `json:"ok"`
	Diff    int `json:"diff"`
	Error   int `json:"error"`
	Ignored int `json:"ignored"`
}

// StorageFile describes the check outcome for one file in .storage/.
type StorageFile struct {
	Key    string `json:"key"`
	Status string `json:"status"`
	Owned  bool   `json:"owned"`
	Detail string `json:"detail,omitempty"`
}

type storeSpec struct {
	version int
	minor   int
	private bool
}

var ownedExtraStores = map[string]storeSpec{
	configentries.StorageKey:         {1, 5, false},
	"http":                           {3, 1, false},
	"http.auth":                      {1, 1, false},
	"backup":                         {1, 9, true},
	"onboarding":                     {4, 1, true},
	"mobile_app":                     {1, 2, false},
	"energy":                         {1, 5, false},
	"core.analytics":                 {1, 1, false},
	"core.network":                   {1, 1, false},
	"core.labs":                      {1, 1, true},
	"homeassistant.exposed_entities": {1, 1, false},
	"frontend_panels":                {1, 1, false},
	"frontend_theme":                 {1, 1, false},
	"frontend.system_data":           {1, 1, false},
	"lovelace":                       {1, 1, false},
	"lovelace_dashboards":            {1, 1, false},
	"lovelace_resources":             {1, 1, false},
	"trace.saved_traces":             {1, 0, false},
	"esphome.encryption_keys":        {1, 1, false},
	"person":                         {2, 1, false},
	"zone":                           {1, 1, false},
	"tag":                            {1, 3, false},
	"input_boolean":                  {1, 1, false},
	"input_button":                   {1, 1, false},
	"input_datetime":                 {1, 1, false},
	"input_number":                   {1, 1, false},
	"input_select":                   {1, 2, false},
	"input_text":                     {1, 1, false},
	"counter":                        {1, 1, false},
	"timer":                          {1, 1, false},
	"schedule":                       {1, 1, false},
}

func ownedStoreSpec(key string) (storeSpec, bool) {
	if s, ok := ownedExtraStores[key]; ok {
		return s, true
	}
	switch {
	case strings.HasPrefix(key, "frontend.user_data_"),
		strings.HasPrefix(key, "lovelace."),
		strings.HasPrefix(key, "esphome."):
		return storeSpec{1, 1, false}, true
	}
	return storeSpec{}, false
}

var registryStoreKeys = []string{
	registry.FloorStorageKey,
	registry.LabelStorageKey,
	registry.CategoryStorageKey,
	registry.AreaStorageKey,
	registry.DeviceStorageKey,
	registry.EntityStorageKey,
	registry.IssueStorageKey,
}

func checkStorage(dir, haVer string) StorageReport {
	rep := StorageReport{
		HAVersionOK: haVer == "" || haVer == compat.HAVersion,
	}
	sd := filepath.Join(dir, storage.Dir)
	entries, err := os.ReadDir(sd)
	if err != nil {
		if os.IsNotExist(err) {
			return rep
		}
		rep.Files = append(rep.Files, StorageFile{Key: storage.Dir, Status: StorageError, Owned: true, Detail: err.Error()})
		rep.Counts.Error++
		return rep
	}

	var names []string
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		// Skip temporary atomic write artifacts left behind by interrupted Python runs.
		if strings.HasPrefix(name, "tmp") && !strings.Contains(name, ".") {
			continue
		}
		names = append(names, name)
	}
	slices.Sort(names)

	results := map[string]StorageFile{}

	// 1. Check the 7 registry stores cleanly (individually if combined Load fails).
	checkRegistryStores(sd, names, results)

	// 2. Check core.config & core.uuid.
	checkCoreConfigStores(sd, names, results)

	// 3. Check core.restore_state.
	if slices.Contains(names, entity.RestoreStorageKey) {
		results[entity.RestoreStorageKey] = checkRestoreStateStore(sd)
	}

	// 4. Check auth & auth_provider.homeassistant.
	checkAuthStores(sd, names, results)

	// 5. Check remaining owned & unowned files.
	for _, name := range names {
		if _, done := results[name]; done {
			continue
		}
		spec, owned := ownedStoreSpec(name)
		if !owned {
			results[name] = StorageFile{
				Key:    name,
				Status: StorageIgnored,
				Owned:  false,
				Detail: "unowned or integration-specific storage file",
			}
			continue
		}
		results[name] = checkGenericStore(sd, name, spec)
	}

	for _, name := range names {
		f := results[name]
		rep.Files = append(rep.Files, f)
		switch f.Status {
		case StorageOK:
			rep.Counts.OK++
		case StorageDiff:
			rep.Counts.Diff++
		case StorageError:
			rep.Counts.Error++
		case StorageIgnored:
			rep.Counts.Ignored++
		}
	}
	return rep
}

func runTempCore(fn func(tmpDir, dstStorage string, h *core.Hass, logs *bytes.Buffer)) {
	tmp, err := os.MkdirTemp("", "hago-mcheck-storage-")
	if err != nil {
		return
	}
	defer func() { _ = os.RemoveAll(tmp) }()
	dst := filepath.Join(tmp, storage.Dir)
	if err := os.MkdirAll(dst, 0o755); err != nil {
		return
	}
	var logs bytes.Buffer
	log := slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelWarn}))
	h := core.New(core.Options{ConfigDir: tmp, Log: log})
	fn(tmp, dst, h, &logs)
}

func copyStorageKeys(srcDir, dstDir string, keys ...string) error {
	for _, k := range keys {
		b, err := os.ReadFile(filepath.Join(srcDir, k))
		if err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(dstDir, k), b, 0o600); err != nil {
			return err
		}
	}
	return nil
}

func checkRegistryStores(srcDir string, present []string, out map[string]StorageFile) {
	var keys []string
	for _, k := range registryStoreKeys {
		if slices.Contains(present, k) {
			keys = append(keys, k)
		}
	}
	if len(keys) == 0 {
		return
	}
	if sf, ok := tryRegistrySubset(srcDir, keys, keys); ok {
		maps.Copy(out, sf)
		return
	}
	// Combined load failed (e.g., one store has an old schema version); test each key individually.
	for _, k := range keys {
		res, _ := tryRegistrySubset(srcDir, []string{k}, []string{k})
		if f, exists := res[k]; exists {
			out[k] = f
		} else {
			out[k] = StorageFile{Key: k, Status: StorageError, Owned: true, Detail: "registry round-trip failed"}
		}
	}
}

func tryRegistrySubset(srcDir string, copyKeys, reportKeys []string) (map[string]StorageFile, bool) {
	out := map[string]StorageFile{}
	allOK := true
	runTempCore(func(_ string, dstDir string, h *core.Hass, logs *bytes.Buffer) {
		if err := copyStorageKeys(srcDir, dstDir, copyKeys...); err != nil {
			allOK = false
			for _, k := range reportKeys {
				out[k] = StorageFile{Key: k, Status: StorageError, Owned: true, Detail: err.Error()}
			}
			return
		}
		var entries *configentries.Manager
		if _, err := os.Stat(filepath.Join(srcDir, configentries.StorageKey)); err == nil {
			if err := copyStorageKeys(srcDir, dstDir, configentries.StorageKey); err == nil {
				entries = configentries.New(h, configentries.Options{ReadOnly: true, Log: slog.New(slog.DiscardHandler)})
				_ = entries.Load()
			}
		}
		reg := registry.New(h, registry.Options{HAVersion: compat.HAVersion, ConfigEntries: entries})
		if err := reg.Load(); err != nil {
			allOK = false
			for _, k := range reportKeys {
				out[k] = StorageFile{Key: k, Status: StorageError, Owned: true, Detail: err.Error()}
			}
			return
		}
		reg.SaveAll()
		if err := reg.Flush(); err != nil {
			allOK = false
			for _, k := range reportKeys {
				out[k] = StorageFile{Key: k, Status: StorageError, Owned: true, Detail: err.Error()}
			}
			return
		}
		warnMsg := strings.TrimSpace(logs.String())
		for _, k := range reportKeys {
			want, _ := os.ReadFile(filepath.Join(srcDir, k))
			got, err := os.ReadFile(filepath.Join(dstDir, k))
			if err != nil {
				out[k] = StorageFile{Key: k, Status: StorageError, Owned: true, Detail: err.Error()}
				continue
			}
			if warnMsg != "" {
				out[k] = StorageFile{Key: k, Status: StorageError, Owned: true, Detail: warnMsg}
				continue
			}
			if note, migrated := migratedNote(want, got); migrated {
				out[k] = StorageFile{Key: k, Status: StorageOK, Owned: true, Detail: note}
				continue
			}
			out[k] = compareBytes(k, got, want, "")
		}
	})
	return out, allOK
}

func checkCoreConfigStores(srcDir string, present []string, out map[string]StorageFile) {
	hasCfg := slices.Contains(present, coreconfig.StorageKey)
	hasID := slices.Contains(present, coreconfig.InstanceIDKey)
	if !hasCfg && !hasID {
		return
	}
	runTempCore(func(_ string, dstDir string, h *core.Hass, logs *bytes.Buffer) {
		if hasCfg {
			if err := copyStorageKeys(srcDir, dstDir, coreconfig.StorageKey); err != nil {
				out[coreconfig.StorageKey] = StorageFile{Key: coreconfig.StorageKey, Status: StorageError, Owned: true, Detail: err.Error()}
			} else {
				cfg := coreconfig.New(h, coreconfig.Options{})
				if err := cfg.Load(); err != nil {
					out[coreconfig.StorageKey] = StorageFile{Key: coreconfig.StorageKey, Status: StorageError, Owned: true, Detail: err.Error()}
				} else if err := cfg.Save(); err != nil {
					out[coreconfig.StorageKey] = StorageFile{Key: coreconfig.StorageKey, Status: StorageError, Owned: true, Detail: err.Error()}
				} else if logs.Len() > 0 {
					out[coreconfig.StorageKey] = StorageFile{Key: coreconfig.StorageKey, Status: StorageError, Owned: true, Detail: strings.TrimSpace(logs.String())}
				} else {
					want, _ := os.ReadFile(filepath.Join(srcDir, coreconfig.StorageKey))
					got, _ := os.ReadFile(filepath.Join(dstDir, coreconfig.StorageKey))
					if note, migrated := migratedNote(want, got); migrated {
						out[coreconfig.StorageKey] = StorageFile{Key: coreconfig.StorageKey, Status: StorageOK, Owned: true, Detail: note}
					} else {
						out[coreconfig.StorageKey] = compareBytes(coreconfig.StorageKey, got, want, "")
					}
				}
			}
		}
		if hasID {
			if err := copyStorageKeys(srcDir, dstDir, coreconfig.InstanceIDKey); err != nil {
				out[coreconfig.InstanceIDKey] = StorageFile{Key: coreconfig.InstanceIDKey, Status: StorageError, Owned: true, Detail: err.Error()}
			} else if _, err := coreconfig.InstanceID(h); err != nil {
				out[coreconfig.InstanceIDKey] = StorageFile{Key: coreconfig.InstanceIDKey, Status: StorageError, Owned: true, Detail: err.Error()}
			} else {
				want, _ := os.ReadFile(filepath.Join(srcDir, coreconfig.InstanceIDKey))
				got, _ := os.ReadFile(filepath.Join(dstDir, coreconfig.InstanceIDKey))
				out[coreconfig.InstanceIDKey] = compareBytes(coreconfig.InstanceIDKey, got, want, "")
			}
		}
	})
}

func checkRestoreStateStore(srcDir string) StorageFile {
	res := StorageFile{Key: entity.RestoreStorageKey, Status: StorageError, Owned: true}
	runTempCore(func(_ string, dstDir string, h *core.Hass, logs *bytes.Buffer) {
		if err := copyStorageKeys(srcDir, dstDir, entity.RestoreStorageKey); err != nil {
			res.Detail = err.Error()
			return
		}
		var entries *configentries.Manager
		if _, err := os.Stat(filepath.Join(srcDir, configentries.StorageKey)); err == nil {
			if err := copyStorageKeys(srcDir, dstDir, configentries.StorageKey); err == nil {
				entries = configentries.New(h, configentries.Options{ReadOnly: true, Log: slog.New(slog.DiscardHandler)})
				_ = entries.Load()
			}
		}
		reg := registry.New(h, registry.Options{HAVersion: compat.HAVersion, ConfigEntries: entries})
		m := entity.NewManager(h, reg, entity.Options{Log: h.Log})
		if err := m.LoadRestoreState(false); err != nil {
			res.Detail = err.Error()
			return
		}
		m.DumpStates()
		if logs.Len() > 0 {
			res.Detail = strings.TrimSpace(logs.String())
			return
		}
		want, _ := os.ReadFile(filepath.Join(srcDir, entity.RestoreStorageKey))
		got, err := os.ReadFile(filepath.Join(dstDir, entity.RestoreStorageKey))
		if err != nil {
			res.Detail = err.Error()
			return
		}
		if bytes.Equal(got, want) {
			res = StorageFile{Key: entity.RestoreStorageKey, Status: StorageOK, Owned: true}
			return
		}
		if sameRestoreRecords(got, want) {
			res = StorageFile{Key: entity.RestoreStorageKey, Status: StorageOK, Owned: true, Detail: "same records (reordered)"}
			return
		}
		res = compareBytes(entity.RestoreStorageKey, got, want, "")
	})
	return res
}

func checkAuthStores(srcDir string, present []string, out map[string]StorageFile) {
	hasAuth := slices.Contains(present, auth.StorageKey)
	hasProv := slices.Contains(present, auth.HassProviderStorageKey)
	if !hasAuth && !hasProv {
		return
	}
	runTempCore(func(_ string, dstDir string, h *core.Hass, logs *bytes.Buffer) {
		var keys []string
		if hasAuth {
			keys = append(keys, auth.StorageKey)
		}
		if hasProv {
			keys = append(keys, auth.HassProviderStorageKey)
		}
		if err := copyStorageKeys(srcDir, dstDir, keys...); err != nil {
			for _, k := range keys {
				out[k] = StorageFile{Key: k, Status: StorageError, Owned: true, Detail: err.Error()}
			}
			return
		}
		var entries *configentries.Manager
		if _, err := os.Stat(filepath.Join(srcDir, configentries.StorageKey)); err == nil {
			if err := copyStorageKeys(srcDir, dstDir, configentries.StorageKey); err == nil {
				entries = configentries.New(h, configentries.Options{ReadOnly: true, Log: slog.New(slog.DiscardHandler)})
				_ = entries.Load()
			}
		}
		reg := registry.New(h, registry.Options{HAVersion: compat.HAVersion, ConfigEntries: entries})
		am, err := auth.New(h, auth.Options{Lookup: auth.RegistryLookup(reg)})
		if err != nil {
			for _, k := range keys {
				out[k] = StorageFile{Key: k, Status: StorageError, Owned: true, Detail: err.Error()}
			}
			return
		}
		if err := am.Store().Flush(); err != nil {
			out[auth.StorageKey] = StorageFile{Key: auth.StorageKey, Status: StorageError, Owned: true, Detail: err.Error()}
		}
		if hasProv {
			hp, err := auth.HassProviderOf(am)
			if err != nil {
				out[auth.HassProviderStorageKey] = StorageFile{Key: auth.HassProviderStorageKey, Status: StorageError, Owned: true, Detail: err.Error()}
			} else if err := hp.Save(); err != nil {
				out[auth.HassProviderStorageKey] = StorageFile{Key: auth.HassProviderStorageKey, Status: StorageError, Owned: true, Detail: err.Error()}
			}
		}
		warnMsg := strings.TrimSpace(logs.String())
		for _, k := range keys {
			if _, already := out[k]; already {
				continue
			}
			if warnMsg != "" {
				out[k] = StorageFile{Key: k, Status: StorageError, Owned: true, Detail: warnMsg}
				continue
			}
			want, _ := os.ReadFile(filepath.Join(srcDir, k))
			got, err := os.ReadFile(filepath.Join(dstDir, k))
			if err != nil {
				out[k] = StorageFile{Key: k, Status: StorageError, Owned: true, Detail: err.Error()}
				continue
			}
			out[k] = compareBytes(k, got, want, "")
		}
	})
}

func checkGenericStore(srcDir, key string, spec storeSpec) StorageFile {
	res := StorageFile{Key: key, Status: StorageError, Owned: true}
	runTempCore(func(_ string, dstDir string, h *core.Hass, _ *bytes.Buffer) {
		if err := copyStorageKeys(srcDir, dstDir, key); err != nil {
			res.Detail = err.Error()
			return
		}
		want, err := os.ReadFile(filepath.Join(srcDir, key))
		if err != nil {
			res.Detail = err.Error()
			return
		}
		if key == configentries.StorageKey {
			ce := configentries.New(h, configentries.Options{Log: slog.New(slog.DiscardHandler)})
			if err := ce.Load(); err != nil {
				res.Detail = err.Error()
				return
			}
			got, err := os.ReadFile(filepath.Join(dstDir, key))
			if err != nil {
				res.Detail = err.Error()
				return
			}
			if note, migrated := migratedNote(want, got); migrated {
				res = StorageFile{Key: key, Status: StorageOK, Owned: true, Detail: note}
				return
			}
			res = compareExtraStoreBytes(key, got, want)
			return
		}
		st := storage.New(h, spec.version, spec.minor, key, storage.Options{Private: spec.private})
		data, err := st.Load()
		if err != nil {
			res.Detail = err.Error()
			return
		}
		if data == nil {
			res = StorageFile{Key: key, Status: StorageOK, Owned: true}
			return
		}
		if err := st.Save(data); err != nil {
			res.Detail = err.Error()
			return
		}
		got, err := os.ReadFile(filepath.Join(dstDir, key))
		if err != nil {
			res.Detail = err.Error()
			return
		}
		res = compareExtraStoreBytes(key, got, want)
	})
	return res
}

func envelopeVersion(raw []byte) (major, minor int, ok bool) {
	v, err := pyval.FromJSON(raw)
	if err != nil {
		return 0, 0, false
	}
	d, ok := v.(*pyval.Dict)
	if !ok {
		return 0, 0, false
	}
	mv, ok := d.GetStr("version")
	if !ok {
		return 0, 0, false
	}
	maj, ok := mv.(int64)
	if !ok {
		return 0, 0, false
	}
	minv := int64(1)
	if mn, ok := d.GetStr("minor_version"); ok {
		if mni, ok := mn.(int64); ok {
			minv = mni
		}
	}
	return int(maj), int(minv), true
}

func migratedNote(want, got []byte) (string, bool) {
	wmaj, wmin, wok := envelopeVersion(want)
	gmaj, gmin, gok := envelopeVersion(got)
	if wok && gok && (wmaj < gmaj || (wmaj == gmaj && wmin < gmin)) {
		return fmt.Sprintf("migrated from %d.%d to %d.%d", wmaj, wmin, gmaj, gmin), true
	}
	return "", false
}

func compareExtraStoreBytes(key string, got, want []byte) StorageFile {
	if bytes.Equal(got, want) {
		return StorageFile{Key: key, Status: StorageOK, Owned: true}
	}
	// Check whether only JSON whitespace/trailing newline differs while data matches.
	gv, errG := pyval.FromJSON(got)
	wv, errW := pyval.FromJSON(want)
	if errG == nil && errW == nil && pyval.Repr(gv) == pyval.Repr(wv) {
		return StorageFile{Key: key, Status: StorageOK, Owned: true, Detail: "json-equivalent (formatting differs)"}
	}
	return compareBytes(key, got, want, "")
}

func compareBytes(key string, got, want []byte, okNote string) StorageFile {
	if bytes.Equal(got, want) {
		return StorageFile{Key: key, Status: StorageOK, Owned: true, Detail: okNote}
	}
	i := 0
	for i < len(got) && i < len(want) && got[i] == want[i] {
		i++
	}
	lo := max(0, i-40)
	return StorageFile{
		Key:    key,
		Status: StorageDiff,
		Owned:  true,
		Detail: fmt.Sprintf("differs at byte %d (hago: %q vs file: %q)", i, got[lo:min(len(got), i+40)], want[lo:min(len(want), i+40)]),
	}
}

func sameRestoreRecords(a, b []byte) bool {
	ia, oka := restoreListItems(a)
	ib, okb := restoreListItems(b)
	if !oka || !okb || len(ia) != len(ib) {
		return false
	}
	slices.Sort(ia)
	slices.Sort(ib)
	return slices.Equal(ia, ib)
}

func restoreListItems(raw []byte) ([]string, bool) {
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

// copyDirForEval copies config files needed for read-only/sandboxed evaluation
// into dst without copying logs or large binaries.
func copyDirForEval(src, dst string) error {
	return filepath.WalkDir(src, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		name := d.Name()
		if rel != "." && (name == ".ssh" || name == ".cache" || name == "deps" || name == "tts" || name == "www" ||
			strings.HasSuffix(name, ".bin") || strings.Contains(name, ".log")) {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		target := filepath.Join(dst, rel)
		switch {
		case d.IsDir():
			return os.MkdirAll(target, 0o755)
		case d.Type()&os.ModeSymlink != 0:
			l, err := os.Readlink(p)
			if err != nil {
				return err
			}
			return os.Symlink(l, target)
		case !d.Type().IsRegular():
			return nil
		}
		in, err := os.Open(p)
		if err != nil {
			return err
		}
		defer in.Close()
		out, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
		if err != nil {
			return err
		}
		if _, err := io.Copy(out, in); err != nil {
			out.Close()
			return err
		}
		return out.Close()
	})
}
