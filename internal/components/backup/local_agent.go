package backup

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

type localEntry struct {
	backup AgentBackup
	path   string
}

// CoreLocalBackupAgent stores backups as .tar files inside <configDir>/backups/,
// matching homeassistant/components/backup/backup.py's CoreLocalBackupAgent.
type CoreLocalBackupAgent struct {
	backupDir string
	log       *slog.Logger

	mu      sync.RWMutex
	loaded  bool
	backups map[string]localEntry
}

// NewCoreLocalBackupAgent creates a local backup agent rooted at <configDir>/backups.
func NewCoreLocalBackupAgent(configDir string, log *slog.Logger) *CoreLocalBackupAgent {
	if log == nil {
		log = slog.Default()
	}
	return &CoreLocalBackupAgent{
		backupDir: filepath.Join(configDir, BackupDirName),
		log:       log,
		backups:   map[string]localEntry{},
	}
}

// Domain returns the backup agent integration domain.
func (a *CoreLocalBackupAgent) Domain() string { return Domain }

// Name returns the display name of the local backup agent.
func (a *CoreLocalBackupAgent) Name() string { return "local" }

// UniqueID returns the unique ID of the local backup agent.
func (a *CoreLocalBackupAgent) UniqueID() string { return "local" }

// AgentID returns the canonical backup.local agent identifier.
func (a *CoreLocalBackupAgent) AgentID() string { return LocalAgentID }

func (a *CoreLocalBackupAgent) ensureLoaded() error {
	a.mu.RLock()
	loaded := a.loaded
	a.mu.RUnlock()
	if loaded {
		return nil
	}

	a.mu.Lock()
	defer a.mu.Unlock()
	if a.loaded {
		return nil
	}

	entries, err := os.ReadDir(a.backupDir)
	if err != nil {
		if os.IsNotExist(err) {
			a.backups = map[string]localEntry{}
			a.loaded = true
			return nil
		}
		return err
	}

	found := map[string]localEntry{}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".tar") {
			continue
		}
		p := filepath.Join(a.backupDir, entry.Name())
		b, err := ReadBackup(p)
		if err != nil {
			a.log.Warn("Unable to read backup", "path", p, "error", err)
			continue
		}
		found[b.BackupID] = localEntry{backup: b, path: p}
	}
	a.backups = found
	a.loaded = true
	return nil
}

// ListBackups returns all readable backups in <configDir>/backups/.
func (a *CoreLocalBackupAgent) ListBackups(_ context.Context) ([]AgentBackup, error) {
	if err := a.ensureLoaded(); err != nil {
		return nil, err
	}
	a.mu.RLock()
	defer a.mu.RUnlock()
	out := make([]AgentBackup, 0, len(a.backups))
	for _, e := range a.backups {
		out = append(out, e.backup)
	}
	return out, nil
}

// GetBackup returns metadata for backupID, verifying the file still exists on disk.
func (a *CoreLocalBackupAgent) GetBackup(_ context.Context, backupID string) (AgentBackup, error) {
	if err := a.ensureLoaded(); err != nil {
		return AgentBackup{}, err
	}
	a.mu.RLock()
	e, ok := a.backups[backupID]
	a.mu.RUnlock()
	if !ok {
		return AgentBackup{}, fmt.Errorf("%w: %s", ErrBackupNotFound, backupID)
	}
	if _, err := os.Stat(e.path); err != nil {
		a.mu.Lock()
		delete(a.backups, backupID)
		a.mu.Unlock()
		return AgentBackup{}, fmt.Errorf("%w: %s", ErrBackupNotFound, backupID)
	}
	return e.backup, nil
}

// BackupPath returns the local file path of an existing backup.
func (a *CoreLocalBackupAgent) BackupPath(backupID string) (string, error) {
	if err := a.ensureLoaded(); err != nil {
		return "", err
	}
	a.mu.RLock()
	e, ok := a.backups[backupID]
	a.mu.RUnlock()
	if !ok {
		return "", fmt.Errorf("%w: %s", ErrBackupNotFound, backupID)
	}
	return e.path, nil
}

// NewBackupPath returns the safe destination path under <configDir>/backups/
// for a newly created or uploaded backup.
func (a *CoreLocalBackupAgent) NewBackupPath(backup AgentBackup) (string, error) {
	fname, err := SuggestedFilename(backup)
	if err != nil {
		return "", err
	}
	cand := filepath.Join(a.backupDir, fname)
	if filepath.Dir(cand) != filepath.Clean(a.backupDir) {
		return "", fmt.Errorf("%w: refusing to write outside %s: %s", ErrInvalidBackupFilename, a.backupDir, cand)
	}
	return cand, nil
}

// RegisterExisting updates the in-memory index after CreateBackup writes
// directly to a local path.
func (a *CoreLocalBackupAgent) RegisterExisting(backup AgentBackup, filePath string) {
	_ = a.ensureLoaded()
	a.mu.Lock()
	a.backups[backup.BackupID] = localEntry{backup: backup, path: filePath}
	a.mu.Unlock()
}

// DownloadBackup opens the backup file for streaming reads.
func (a *CoreLocalBackupAgent) DownloadBackup(ctx context.Context, backupID string) (io.ReadCloser, error) {
	if _, err := a.GetBackup(ctx, backupID); err != nil {
		return nil, err
	}
	p, err := a.BackupPath(backupID)
	if err != nil {
		return nil, err
	}
	return os.Open(p)
}

// UploadBackup writes the streamed backup atomically into <configDir>/backups/.
func (a *CoreLocalBackupAgent) UploadBackup(ctx context.Context, backup AgentBackup, openStream func(context.Context) (io.ReadCloser, error), onProgress ProgressCallback) error {
	if err := a.ensureLoaded(); err != nil {
		return err
	}
	dstPath, err := a.NewBackupPath(backup)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(dstPath), 0o755); err != nil {
		return err
	}
	rc, err := openStream(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = rc.Close() }()

	tmp, err := os.CreateTemp(a.backupDir, ".upload-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	success := false
	defer func() {
		_ = tmp.Close()
		if !success {
			_ = os.Remove(tmpName)
		}
	}()

	var written int64
	buf := make([]byte, 256*1024)
	for {
		n, readErr := rc.Read(buf)
		if n > 0 {
			if _, wErr := tmp.Write(buf[:n]); wErr != nil {
				return wErr
			}
			written += int64(n)
			if onProgress != nil {
				onProgress(written)
			}
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			return readErr
		}
	}
	if err := tmp.Sync(); err != nil {
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, dstPath); err != nil {
		return err
	}
	success = true

	backup.Size = written
	a.mu.Lock()
	a.backups[backup.BackupID] = localEntry{backup: backup, path: dstPath}
	a.mu.Unlock()
	return nil
}

// DeleteBackup removes the backup archive from disk and from the index.
func (a *CoreLocalBackupAgent) DeleteBackup(_ context.Context, backupID string) error {
	if err := a.ensureLoaded(); err != nil {
		return err
	}
	a.mu.Lock()
	e, ok := a.backups[backupID]
	if !ok {
		a.mu.Unlock()
		return fmt.Errorf("%w: %s", ErrBackupNotFound, backupID)
	}
	if err := os.Remove(e.path); err != nil && !os.IsNotExist(err) {
		a.mu.Unlock()
		return err
	}
	delete(a.backups, backupID)
	a.mu.Unlock()
	return nil
}
