// Package storage implements Home Assistant's .storage JSON store
// (homeassistant/helpers/storage.py): a versioned envelope
// {"version", "minor_version", "key", "data"} written atomically as orjson
// with two-space indentation, delayed (coalesced) saves and a flush when
// the instance reaches the final-write stage.
//
// Only data written at the supported storage version is read (overview
// decision P2): older versions are refused because hago does not port HA's
// migrations, newer major versions are refused as HA refuses them.
package storage

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
)

// Dir is STORAGE_DIR.
const Dir = ".storage"

// UnsupportedVersionError is HA's UnsupportedStorageVersionError: the file
// has a newer major version than this build reads.
type UnsupportedVersionError struct {
	Key          string
	Found, Max   int
	FoundMinor   int
	SupportMinor int
}

func (e *UnsupportedVersionError) Error() string {
	return fmt.Sprintf("Storage file %s has version %d which is newer than the max supported version %d; upgrade Home Assistant or restore from a backup", e.Key, e.Found, e.Max)
}

// MigrationUnsupportedError is returned for a file written at an older
// storage version: hago reads only the version of the pinned HA release.
type MigrationUnsupportedError struct {
	Key                 string
	Version, Minor      int
	WantVersion, WantMn int
}

func (e *MigrationUnsupportedError) Error() string {
	return fmt.Sprintf("Storage file %s has version %d.%d but version %d.%d is required; migrating older storage is not supported, upgrade Home Assistant to the pinned release and start it once before switching", e.Key, e.Version, e.Minor, e.WantVersion, e.WantMn)
}

// CorruptError is returned when a storage file is not valid JSON or not a
// storage envelope.
type CorruptError struct {
	Key, Path  string
	Err        error
	jsonSyntax bool
}

func (e *CorruptError) Error() string {
	return fmt.Sprintf("Unrecoverable error decoding storage %s at %s: %v", e.Key, e.Path, e.Err)
}

func (e *CorruptError) Unwrap() error { return e.Err }

// CorruptEvent describes a corrupt storage file that was renamed aside on Load.
type CorruptEvent struct {
	Key          string
	OriginalPath string
	CorruptPath  string
	ISOTime      string
	Err          error
}

var corruptStates sync.Map // *core.Hass -> *corruptState

type corruptState struct {
	mu      sync.Mutex
	handler func(CorruptEvent)
	pending []CorruptEvent
}

func getCorruptState(h *core.Hass) *corruptState {
	if h == nil {
		return nil
	}
	if v, ok := corruptStates.Load(h); ok {
		return v.(*corruptState)
	}
	st := &corruptState{}
	actual, loaded := corruptStates.LoadOrStore(h, st)
	if !loaded {
		h.OnFinalWrite(func(context.Context) {
			corruptStates.Delete(h)
		})
	}
	return actual.(*corruptState)
}

// SetCorruptHandler registers a callback invoked whenever a corrupt .storage
// file is moved aside on Load (used by bootstrap to create HA's
// storage_corruption repair issue). Any events recorded earlier during startup
// are delivered immediately.
func SetCorruptHandler(h *core.Hass, fn func(CorruptEvent)) {
	st := getCorruptState(h)
	if st == nil {
		return
	}
	st.mu.Lock()
	st.handler = fn
	pending := st.pending
	st.pending = nil
	st.mu.Unlock()
	if fn != nil {
		for _, ev := range pending {
			fn(ev)
		}
	}
}

func recordCorruptEvent(h *core.Hass, ev CorruptEvent) {
	st := getCorruptState(h)
	if st == nil {
		return
	}
	st.mu.Lock()
	fn := st.handler
	if fn == nil {
		st.pending = append(st.pending, ev)
		st.mu.Unlock()
		return
	}
	st.mu.Unlock()
	fn(ev)
}

// Options configure a Store.
type Options struct {
	// Private stores the file with mode 0600 instead of 0644.
	Private bool
	// ReadOnly loads but never writes (migrate-check).
	ReadOnly bool
	// AfterFunc schedules delayed writes; defaults to time.AfterFunc.
	AfterFunc func(d time.Duration, f func()) (stop func() bool)
	// Now is the monotonic time source for delayed writes; defaults to
	// time.Now.
	Now func() time.Time
	// Migrate upgrades data from an older (major, minor) storage version
	// when present (Store._async_migrate_func).
	Migrate func(oldMajor, oldMinor int, oldData any) (any, error)
	// MaxReadableVersion, when greater than Version, allows reading files
	// with a higher major version up to MaxReadableVersion (HA's
	// _MAX_READABLE_VERSION).
	MaxReadableVersion int
}

// Store is one .storage/<key> file.
type Store struct {
	Key          string
	Version      int
	MinorVersion int

	hass               *core.Hass
	path               string
	private            bool
	afterFunc          func(time.Duration, func()) func() bool
	now                func() time.Time
	migrate            func(int, int, any) (any, error)
	maxReadableVersion int

	mu         sync.Mutex
	readOnly   bool
	pending    bool
	data       any
	dataFunc   func() any
	stopTimer  func() bool
	timerGen   uint64
	timerWhen  time.Time
	nextWrite  time.Time
	finalHook  bool
	writeMu    sync.Mutex
	writeCount int
}

// New returns a store for key under h.ConfigDir/.storage.
func New(h *core.Hass, version, minorVersion int, key string, o Options) *Store {
	maxReadable := max(o.MaxReadableVersion, version)
	s := &Store{
		Key:                key,
		Version:            version,
		MinorVersion:       minorVersion,
		hass:               h,
		path:               filepath.Join(h.ConfigDir, Dir, key),
		private:            o.Private,
		readOnly:           o.ReadOnly,
		afterFunc:          o.AfterFunc,
		now:                o.Now,
		migrate:            o.Migrate,
		maxReadableVersion: maxReadable,
	}
	if s.afterFunc == nil {
		s.afterFunc = func(d time.Duration, f func()) func() bool { return time.AfterFunc(d, f).Stop }
	}
	if s.now == nil {
		s.now = time.Now
	}
	return s
}

// Path returns the file path.
func (s *Store) Path() string { return s.path }

// MakeReadOnly makes the store read-only; it cannot be undone.
func (s *Store) MakeReadOnly() {
	s.mu.Lock()
	s.readOnly = true
	s.mu.Unlock()
}

// Load reads the store. It returns nil data if the file does not exist.
// Pending (not yet written) data is returned instead of the file content,
// as HA does.
func (s *Store) Load() (any, error) {
	s.mu.Lock()
	if s.pending {
		data, fn := s.data, s.dataFunc
		s.mu.Unlock()
		if fn != nil {
			data = fn()
		}
		// Round trip through JSON: a deep copy that callers may mutate.
		b, err := pyval.Orjson(data)
		if err != nil {
			return nil, err
		}
		return pyval.FromJSON(b)
	}
	readOnly := s.readOnly
	s.mu.Unlock()

	raw, err := os.ReadFile(s.path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var logMigrate func(oldMajor, oldMinor int)
	if s.hass != nil && s.hass.Log != nil {
		logMigrate = func(oldMajor, oldMinor int) {
			s.hass.Log.Info("Migrating storage", "key", s.Key,
				"from", fmt.Sprintf("%d.%d", oldMajor, oldMinor),
				"to", fmt.Sprintf("%d.%d", s.Version, s.MinorVersion))
		}
	}
	data, rewrite, err := decodeWithMigrate(raw, s.Key, s.Version, s.MinorVersion, s.maxReadableVersion, s.migrate, logMigrate)
	if err != nil {
		if ce, ok := errors.AsType[*CorruptError](err); ok {
			ce.Path = s.path
			if ce.jsonSyntax && !readOnly {
				isotime := s.now().UTC().Format("2006-01-02T15:04:05.999999+00:00")
				corruptPath := s.path + ".corrupt." + isotime
				if renameErr := os.Rename(s.path, corruptPath); renameErr == nil {
					if s.hass != nil && s.hass.Log != nil {
						s.hass.Log.Error(
							"Unrecoverable error decoding storage; corrupt file moved aside",
							"key", s.Key, "path", s.path, "corrupt_path", corruptPath, "error", ce.Err,
						)
					}
					recordCorruptEvent(s.hass, CorruptEvent{
						Key:          s.Key,
						OriginalPath: s.path,
						CorruptPath:  corruptPath,
						ISOTime:      isotime,
						Err:          ce.Err,
					})
					return nil, nil
				}
			}
		}
		return nil, err
	}
	if rewrite {
		// HA rewrites both migrated older files and newer minor versions at
		// its own (version, minor_version).
		if err := s.Save(data); err != nil {
			return nil, err
		}
	}
	return data, nil
}

// Decode checks a storage envelope and returns its data. newerMinor reports
// a file written by a newer minor version of the supported major version,
// which HA reads as is (and rewrites at its own minor version).
func Decode(raw []byte, key string, version, minor int) (data any, newerMinor bool, err error) {
	return decodeWithMigrate(raw, key, version, minor, version, nil, nil)
}

func decodeWithMigrate(raw []byte, key string, version, minor, maxReadable int, migrate func(int, int, any) (any, error), logMigrate func(int, int)) (data any, rewrite bool, err error) {
	v, err := pyval.FromJSON(raw)
	if err != nil {
		return nil, false, &CorruptError{Key: key, Err: err, jsonSyntax: true}
	}
	env, ok := v.(*pyval.Dict)
	if !ok {
		return nil, false, &CorruptError{Key: key, Err: errors.New("not a JSON object")}
	}
	if env.Len() == 0 {
		return nil, false, nil
	}
	fileVersion, ok := intField(env, "version")
	if !ok {
		return nil, false, &CorruptError{Key: key, Err: errors.New("missing version")}
	}
	fileMinor := 1
	if _, present := env.GetStr("minor_version"); present {
		if fileMinor, ok = intField(env, "minor_version"); !ok {
			return nil, false, &CorruptError{Key: key, Err: errors.New("invalid minor_version")}
		}
	}
	data, ok = env.GetStr("data")
	if !ok {
		return nil, false, &CorruptError{Key: key, Err: errors.New("missing data")}
	}
	if maxReadable < version {
		maxReadable = version
	}
	switch {
	case fileVersion > maxReadable:
		return nil, false, &UnsupportedVersionError{Key: key, Found: fileVersion, Max: maxReadable, FoundMinor: fileMinor, SupportMinor: minor}
	case fileVersion > version:
		// Readable future major version (e.g. backup _MAX_READABLE_VERSION = 2).
		if migrate != nil {
			if logMigrate != nil {
				logMigrate(fileVersion, fileMinor)
			}
			migrated, err := migrate(fileVersion, fileMinor, data)
			if err != nil {
				return nil, false, err
			}
			return migrated, true, nil
		}
		return data, true, nil
	case fileVersion < version || fileMinor < minor:
		if migrate == nil {
			return nil, false, &MigrationUnsupportedError{Key: key, Version: fileVersion, Minor: fileMinor, WantVersion: version, WantMn: minor}
		}
		if logMigrate != nil {
			logMigrate(fileVersion, fileMinor)
		}
		migrated, err := migrate(fileVersion, fileMinor, data)
		if err != nil {
			return nil, false, err
		}
		return migrated, true, nil
	}
	return data, fileMinor > minor, nil
}

func intField(d *pyval.Dict, key string) (int, bool) {
	v, ok := d.GetStr(key)
	if !ok {
		return 0, false
	}
	i, ok := v.(int64)
	return int(i), ok
}

// Encode returns the file content HA writes for data: the envelope as
// orjson with OPT_INDENT_2 and no trailing newline.
func Encode(key string, version, minor int, data any) ([]byte, error) {
	env := pyval.DictOf("version", int64(version), "minor_version", int64(minor), "key", key, "data", data)
	s, err := pyval.JSONDumps(env, pyval.JSONOptions{Indent: 2, Orjson: true})
	if err != nil {
		return nil, fmt.Errorf("Bad data for %s: %w", key, err)
	}
	return []byte(s), nil
}

// Save writes data now (or at final write if the instance is stopping).
func (s *Store) Save(data any) error {
	s.mu.Lock()
	s.pending, s.data, s.dataFunc = true, data, nil
	if s.hass.State() == core.StateStopping {
		s.ensureFinalWriteLocked()
		s.mu.Unlock()
		return nil
	}
	s.mu.Unlock()
	return s.writePending()
}

// DelaySave schedules fn to be called and its result written after delay.
// Repeated calls coalesce into one write, as async_delay_save does: a later
// call never makes the write happen earlier than an already scheduled one.
func (s *Store) DelaySave(fn func() any, delay time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pending, s.data, s.dataFunc = true, nil, fn
	nextWhen := s.now().Add(delay)
	if s.stopTimer != nil && s.timerWhen.Before(nextWhen) {
		s.nextWrite = nextWhen
		return
	}
	s.cancelTimerLocked()
	s.ensureFinalWriteLocked()
	if s.hass.State() == core.StateStopping {
		return
	}
	s.scheduleLocked(nextWhen)
}

func (s *Store) scheduleLocked(when time.Time) {
	s.timerGen++
	gen := s.timerGen
	s.timerWhen = when
	s.stopTimer = s.afterFunc(when.Sub(s.now()), func() { s.timerFired(gen) })
}

func (s *Store) cancelTimerLocked() {
	if s.stopTimer != nil {
		s.stopTimer()
		s.stopTimer = nil
	}
	s.timerGen++
	s.nextWrite = time.Time{}
}

func (s *Store) timerFired(gen uint64) {
	s.mu.Lock()
	if s.stopTimer == nil || s.timerGen != gen {
		s.mu.Unlock()
		return
	}
	if s.now().Before(s.nextWrite) {
		// Fired early: DelaySave was called again with a later deadline.
		s.scheduleLocked(s.nextWrite)
		s.mu.Unlock()
		return
	}
	s.stopTimer = nil
	s.nextWrite = time.Time{}
	if s.hass.State() == core.StateStopping {
		s.ensureFinalWriteLocked()
		s.mu.Unlock()
		return
	}
	s.mu.Unlock()
	if err := s.writePending(); err != nil {
		s.hass.Log.Error("Error writing config", "key", s.Key, "error", err)
	}
}

// ensureFinalWriteLocked registers the final-write flush once.
func (s *Store) ensureFinalWriteLocked() {
	if s.finalHook {
		return
	}
	s.finalHook = true
	s.hass.OnFinalWrite(func(context.Context) {
		if err := s.Flush(); err != nil {
			s.hass.Log.Error("Error writing config", "key", s.Key, "error", err)
		}
	})
}

// Flush writes pending data now, if any.
func (s *Store) Flush() error { return s.writePending() }

// Pending reports whether a write is scheduled or deferred.
func (s *Store) Pending() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.pending
}

func (s *Store) writePending() error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	s.mu.Lock()
	s.cancelTimerLocked()
	if !s.pending {
		s.mu.Unlock()
		return nil
	}
	data, fn, readOnly := s.data, s.dataFunc, s.readOnly
	s.pending, s.data, s.dataFunc = false, nil, nil
	s.mu.Unlock()
	if readOnly {
		return nil
	}
	if fn != nil {
		data = fn()
	}
	b, err := Encode(s.Key, s.Version, s.MinorVersion, data)
	if err == nil {
		err = WriteAtomic(s.path, b, s.private)
	}
	if err == nil {
		s.mu.Lock()
		s.writeCount++
		s.mu.Unlock()
	}
	return err
}

// Writes returns how many times the file was written (for tests).
func (s *Store) Writes() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.writeCount
}

// Remove cancels pending writes and deletes the file.
func (s *Store) Remove() error {
	s.mu.Lock()
	s.pending, s.data, s.dataFunc = false, nil, nil
	s.cancelTimerLocked()
	s.mu.Unlock()
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if err := os.Remove(s.path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// WriteAtomic writes data to a temporary file in the target directory,
// fsyncs it and renames it into place, as HA's write_utf8_file_atomic
// (atomicwrites) does. The file mode is 0644, or 0600 when private.
func WriteAtomic(path string, data []byte, private bool) (err error) {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, "tmp"+filepath.Base(path))
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer func() {
		if err != nil {
			_ = f.Close()
			_ = os.Remove(tmp)
		}
	}()
	if !private {
		if err = f.Chmod(0o644); err != nil {
			return err
		}
	}
	if _, err = f.Write(data); err != nil {
		return err
	}
	if err = f.Sync(); err != nil {
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	if err = os.Rename(tmp, path); err != nil {
		return err
	}
	if d, derr := os.Open(dir); derr == nil {
		_ = d.Sync()
		_ = d.Close()
	}
	return nil
}
