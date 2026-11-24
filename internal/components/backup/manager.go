package backup

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/gonzalop/hago/internal/compat"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/securetar"
)

const defaultLockTimeout = 30 * time.Second

// RecorderLocker is the minimal interface BackupManager needs from recorder.
type RecorderLocker interface {
	LockDatabase(ctx context.Context) error
	UnlockDatabase() bool
}

// Hook runs integration pre/post backup actions (such as locking and
// unlocking the recorder SQLite database).
type Hook struct {
	Domain     string
	PreBackup  func(ctx context.Context) error
	PostBackup func(ctx context.Context) error
}

// ManagerOptions configures a BackupManager.
type ManagerOptions struct {
	Hass             *core.Hass
	ConfigDir        string
	HAVersion        string
	Recorder         RecorderLocker
	Log              *slog.Logger
	Now              func() time.Time
	SecureTarVersion int // 0 defaults to securetar.DefaultVersion (3)
}

// CreateBackupParams configures BackupManager.CreateBackup.
type CreateBackupParams struct {
	AgentIDs              []string
	ExtraMetadata         map[string]any
	IncludeAddons         []string
	IncludeAllAddons      bool
	IncludeDatabase       bool
	IncludeFolders        []Folder
	IncludeHomeAssistant  bool
	Name                  string
	Password              string
	WithAutomaticSettings bool
}

// Manager coordinates backup agents, configuration persistence, recorder
// synchronization hooks, backup creation, listing, deletion, and restore.
type Manager struct {
	hass             *core.Hass
	configDir        string
	tempDir          string
	haVersion        string
	log              *slog.Logger
	now              func() time.Time
	secureTarVersion int

	Store  *Store
	Config *ConfigManager
	Known  *KnownBackups

	stateMu sync.Mutex
	state   ManagerState

	agentsMu    sync.RWMutex
	agents      map[string]Agent
	localAgents map[string]LocalAgent

	hooksMu sync.RWMutex
	hooks   []Hook

	subsMu  sync.Mutex
	nextSub int
	subs    map[int]func(ManagerEvent)
}

// NewManager creates a BackupManager with CoreLocalBackupAgent and optional
// recorder coordination hook.
func NewManager(o ManagerOptions) *Manager {
	configDir := o.ConfigDir
	if configDir == "" && o.Hass != nil {
		configDir = o.Hass.ConfigDir
	}
	haVersion := o.HAVersion
	if haVersion == "" {
		haVersion = compat.HAVersion
	}
	log := o.Log
	if log == nil {
		log = slog.Default()
	}
	nowFn := o.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	stVer := o.SecureTarVersion
	if stVer == 0 {
		stVer = securetar.DefaultVersion
	}

	store, cfg, known := NewStore(o.Hass)
	m := &Manager{
		hass:             o.Hass,
		configDir:        configDir,
		tempDir:          filepath.Join(configDir, TempBackupDirName),
		haVersion:        haVersion,
		log:              log,
		now:              nowFn,
		secureTarVersion: stVer,
		Store:            store,
		Config:           cfg,
		Known:            known,
		state:            StateIdle,
		agents:           map[string]Agent{},
		localAgents:      map[string]LocalAgent{},
		subs:             map[int]func(ManagerEvent){},
	}

	local := NewCoreLocalBackupAgent(configDir, log)
	m.RegisterAgent(local)

	if o.Recorder != nil {
		rec := o.Recorder
		m.RegisterHook(Hook{
			Domain: "recorder",
			PreBackup: func(ctx context.Context) error {
				lockCtx := ctx
				var cancel context.CancelFunc
				if _, ok := ctx.Deadline(); !ok {
					lockCtx, cancel = context.WithTimeout(ctx, defaultLockTimeout)
					defer cancel()
				}
				return rec.LockDatabase(lockCtx)
			},
			PostBackup: func(context.Context) error {
				if !rec.UnlockDatabase() {
					return fmt.Errorf("%w: could not release database write lock", ErrPostBackupFailed)
				}
				return nil
			},
		})
	}
	return m
}

// Load reads persisted backup config and known backup metadata from .storage/backup.
func (m *Manager) Load() error {
	return m.Store.Load()
}

// State returns the current manager state.
func (m *Manager) State() ManagerState {
	m.stateMu.Lock()
	defer m.stateMu.Unlock()
	return m.state
}

// SubscribeEvents registers a listener notified of state/stage transitions.
func (m *Manager) SubscribeEvents(fn func(ManagerEvent)) (cancel func()) {
	m.subsMu.Lock()
	m.nextSub++
	id := m.nextSub
	m.subs[id] = fn
	m.subsMu.Unlock()
	return func() {
		m.subsMu.Lock()
		delete(m.subs, id)
		m.subsMu.Unlock()
	}
}

func (m *Manager) emitEvent(ev ManagerEvent) {
	m.stateMu.Lock()
	m.state = ev.ManagerState
	m.stateMu.Unlock()

	m.subsMu.Lock()
	fns := make([]func(ManagerEvent), 0, len(m.subs))
	for _, fn := range m.subs {
		fns = append(fns, fn)
	}
	m.subsMu.Unlock()

	for _, fn := range fns {
		fn(ev)
	}
}

// RegisterAgent registers a backup agent (and tracks it as LocalAgent when implemented).
func (m *Manager) RegisterAgent(a Agent) {
	m.agentsMu.Lock()
	defer m.agentsMu.Unlock()
	m.agents[a.AgentID()] = a
	if la, ok := a.(LocalAgent); ok {
		m.localAgents[a.AgentID()] = la
	}
}

// UnregisterAgent removes an agent by agent_id.
func (m *Manager) UnregisterAgent(agentID string) {
	m.agentsMu.Lock()
	defer m.agentsMu.Unlock()
	delete(m.agents, agentID)
	delete(m.localAgents, agentID)
}

// Agents returns a snapshot map of registered agents keyed by agent_id.
func (m *Manager) Agents() map[string]Agent {
	m.agentsMu.RLock()
	defer m.agentsMu.RUnlock()
	return maps.Clone(m.agents)
}

// RegisterHook registers a pre/post backup hook.
func (m *Manager) RegisterHook(h Hook) {
	m.hooksMu.Lock()
	defer m.hooksMu.Unlock()
	m.hooks = append(m.hooks, h)
}

// PreBackupActions runs all registered pre-backup hooks (e.g. locking recorder).
func (m *Manager) PreBackupActions(ctx context.Context) error {
	m.hooksMu.RLock()
	hooks := append([]Hook(nil), m.hooks...)
	m.hooksMu.RUnlock()

	for _, h := range hooks {
		if h.PreBackup == nil {
			continue
		}
		if err := h.PreBackup(ctx); err != nil {
			return fmt.Errorf("%w: %s: %w", ErrPreBackupFailed, h.Domain, err)
		}
	}
	return nil
}

// PostBackupActions runs all registered post-backup hooks (e.g. unlocking recorder).
func (m *Manager) PostBackupActions(ctx context.Context) error {
	m.hooksMu.RLock()
	hooks := append([]Hook(nil), m.hooks...)
	m.hooksMu.RUnlock()

	var errs []error
	for _, h := range hooks {
		if h.PostBackup == nil {
			continue
		}
		if err := h.PostBackup(ctx); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", h.Domain, err))
		}
	}
	if len(errs) > 0 {
		return fmt.Errorf("%w: %w", ErrPostBackupFailed, errors.Join(errs...))
	}
	return nil
}

// CreateBackup generates a Core backup, stores/uploads it to agentIDs (defaulting
// to backup.local when empty), updates KnownBackups, and returns the result.
func (m *Manager) CreateBackup(ctx context.Context, p CreateBackupParams) (*ManagerBackup, error) {
	if len(p.IncludeAddons) > 0 || p.IncludeAllAddons || len(p.IncludeFolders) > 0 {
		return nil, fmt.Errorf("%w: addons and folders are not supported by core backup", ErrBackupReaderWriter)
	}
	if !p.IncludeHomeAssistant {
		return nil, fmt.Errorf("%w: Home Assistant must be included in backup", ErrBackupReaderWriter)
	}

	agentIDs := p.AgentIDs
	if len(agentIDs) == 0 {
		agentIDs = []string{LocalAgentID}
	}

	m.stateMu.Lock()
	if m.state != StateIdle {
		cur := m.state
		m.stateMu.Unlock()
		return nil, fmt.Errorf("%w: backup manager busy (%s)", ErrBackupManager, cur)
	}
	m.state = StateCreateBackup
	m.stateMu.Unlock()

	inProg := string(CreateStateInProgress)
	stageHA := string(CreateStageHomeAssistant)
	stageFinish := string(CreateStageFinishingFile)
	stageUpload := string(CreateStageUploadToAgents)
	doneState := string(CreateStateCompleted)
	failState := string(CreateStateFailed)

	m.emitEvent(ManagerEvent{ManagerState: StateCreateBackup, State: &inProg})
	defer m.emitEvent(ManagerEvent{ManagerState: StateIdle})

	failEvent := func(reason string) {
		m.emitEvent(ManagerEvent{
			ManagerState: StateCreateBackup,
			Reason:       &reason,
			State:        &failState,
		})
	}

	now := m.now()
	dateStr := now.Format(time.RFC3339Nano)
	name := p.Name
	if name == "" {
		name = "Automatic backup " + m.haVersion
	}
	if err := ValidateSafeName(name); err != nil {
		failEvent("invalid_backup_filename")
		return nil, err
	}
	backupID := GenerateBackupID(dateStr, name)

	// Respect per-agent protected=false for backup.local when matching HA
	// CoreBackupReaderWriter.
	password := p.Password
	if slices.Contains(agentIDs, LocalAgentID) && !m.Config.AgentProtected(LocalAgentID) {
		password = ""
	}
	isProtected := password != ""

	extra := p.ExtraMetadata
	if extra == nil {
		extra = map[string]any{}
	}
	haVer := m.haVersion
	agentBackup := AgentBackup{
		Addons:                []AddonInfo{},
		BackupID:              backupID,
		Date:                  dateStr,
		DatabaseIncluded:      p.IncludeDatabase,
		ExtraMetadata:         extra,
		Folders:               []Folder{},
		HomeAssistantIncluded: true,
		HomeAssistantVersion:  &haVer,
		Name:                  name,
		Protected:             isProtected,
	}

	m.agentsMu.RLock()
	localAgent, hasLocalAgent := m.localAgents[LocalAgentID]
	agentsSnap := maps.Clone(m.agents)
	m.agentsMu.RUnlock()

	wantLocal := slices.Contains(agentIDs, LocalAgentID)
	var localPath string
	if wantLocal && hasLocalAgent {
		var err error
		localPath, err = localAgent.NewBackupPath(agentBackup)
		if err != nil {
			failEvent("invalid_backup_filename")
			return nil, err
		}
	}

	m.emitEvent(ManagerEvent{ManagerState: StateCreateBackup, Stage: &stageHA, State: &inProg})

	tmpPath, size, err := m.writeBackupTar(ctx, &agentBackup, localPath, password, now)
	if err != nil {
		failEvent("backup_reader_writer_error")
		return nil, err
	}
	agentBackup.Size = size
	if localPath == "" {
		defer func() { _ = os.Remove(tmpPath) }()
	}

	m.emitEvent(ManagerEvent{ManagerState: StateCreateBackup, Stage: &stageFinish, State: &inProg})
	if localPath != "" && wantLocal && hasLocalAgent {
		localAgent.RegisterExisting(agentBackup, localPath)
	}

	m.emitEvent(ManagerEvent{ManagerState: StateCreateBackup, Stage: &stageUpload, State: &inProg})

	agentStatus := map[string]AgentBackupStatus{}
	var failedAgents []string
	var uploadErrs []error

	for _, id := range agentIDs {
		ag, ok := agentsSnap[id]
		if !ok {
			failedAgents = append(failedAgents, id)
			continue
		}
		if id == LocalAgentID && localPath != "" {
			agentStatus[id] = AgentBackupStatus{Protected: agentBackup.Protected, Size: size}
			continue
		}
		srcPath := tmpPath
		if localPath != "" {
			srcPath = localPath
		}
		err := ag.UploadBackup(ctx, agentBackup, func(context.Context) (io.ReadCloser, error) {
			return os.Open(srcPath)
		}, nil)
		if err != nil {
			failedAgents = append(failedAgents, id)
			uploadErrs = append(uploadErrs, fmt.Errorf("%s: %w", id, err))
			continue
		}
		agentStatus[id] = AgentBackupStatus{Protected: agentBackup.Protected, Size: size}
	}

	if len(agentStatus) == 0 && len(uploadErrs) > 0 {
		failEvent("upload_failed")
		return nil, errors.Join(uploadErrs...)
	}

	m.Known.Add(KnownBackup{
		BackupID:       backupID,
		FailedAddons:   []AddonInfo{},
		FailedAgentIDs: failedAgents,
		FailedFolders:  []Folder{},
	})

	autoFlag := p.WithAutomaticSettings
	mb := &ManagerBackup{
		BaseBackup:            agentBackup.BaseBackup,
		Agents:                agentStatus,
		FailedAddons:          []AddonInfo{},
		FailedAgentIDs:        failedAgents,
		FailedFolders:         []Folder{},
		WithAutomaticSettings: &autoFlag,
	}

	m.emitEvent(ManagerEvent{ManagerState: StateCreateBackup, State: &doneState})
	return mb, nil
}

func (m *Manager) writeBackupTar(ctx context.Context, backup *AgentBackup, localDest, password string, modTime time.Time) (tmpOrDest string, size int64, retErr error) {
	if err := m.PreBackupActions(ctx); err != nil {
		return "", 0, err
	}
	defer func() {
		postErr := m.PostBackupActions(context.Background())
		if postErr != nil {
			if retErr != nil {
				retErr = errors.Join(retErr, postErr)
			} else {
				retErr = postErr
			}
		}
	}()

	stageDir := m.tempDir
	if localDest != "" {
		stageDir = filepath.Dir(localDest)
	}
	if err := os.MkdirAll(stageDir, 0o755); err != nil {
		return "", 0, fmt.Errorf("%w: failed to create backup dir %s: %w", ErrBackupReaderWriter, stageDir, err)
	}

	tmp, err := os.CreateTemp(stageDir, ".backup-*.tmp")
	if err != nil {
		return "", 0, fmt.Errorf("%w: create temp archive: %w", ErrBackupReaderWriter, err)
	}
	tmpName := tmp.Name()
	success := false
	defer func() {
		_ = tmp.Close()
		if !success {
			_ = os.Remove(tmpName)
		}
	}()

	aw, err := securetar.NewArchiveWriter(tmp, password, m.secureTarVersion)
	if err != nil {
		return "", 0, fmt.Errorf("%w: %w", ErrBackupReaderWriter, err)
	}

	haVer := m.haVersion
	if backup.HomeAssistantVersion != nil {
		haVer = *backup.HomeAssistantVersion
	}
	meta := ArchiveMeta{
		Compressed: true,
		Date:       backup.Date,
		Extra:      backup.ExtraMetadata,
		HomeAssistant: &HomeAssistantMeta{
			ExcludeDatabase: !backup.DatabaseIncluded,
			Version:         haVer,
		},
		Name:      backup.Name,
		Protected: backup.Protected,
		Slug:      backup.BackupID,
		Type:      "partial",
		Version:   2,
	}
	metaBytes, err := json.Marshal(meta)
	if err != nil {
		return "", 0, err
	}
	if err := aw.AddBytes("./backup.json", metaBytes, modTime); err != nil {
		return "", 0, fmt.Errorf("%w: write backup.json: %w", ErrBackupReaderWriter, err)
	}

	inner, err := aw.CreateInnerTar("./homeassistant.tar.gz", true)
	if err != nil {
		return "", 0, fmt.Errorf("%w: create inner tar: %w", ErrBackupReaderWriter, err)
	}
	err = securetar.AtomicContentsAdd(inner.Tar(), m.configDir, func(relPath string) bool {
		return IsExcluded(relPath, backup.DatabaseIncluded)
	}, "data")
	if err != nil {
		_ = inner.Close()
		return "", 0, fmt.Errorf("%w: add config contents: %w", ErrBackupReaderWriter, err)
	}
	if err := inner.Close(); err != nil {
		return "", 0, fmt.Errorf("%w: close inner tar: %w", ErrBackupReaderWriter, err)
	}
	if err := aw.Close(); err != nil {
		return "", 0, fmt.Errorf("%w: close outer tar: %w", ErrBackupReaderWriter, err)
	}
	if err := tmp.Sync(); err != nil {
		return "", 0, err
	}
	fi, err := tmp.Stat()
	if err != nil {
		return "", 0, err
	}
	if err := tmp.Close(); err != nil {
		return "", 0, err
	}

	outPath := tmpName
	if localDest != "" {
		if err := os.Rename(tmpName, localDest); err != nil {
			return "", 0, err
		}
		outPath = localDest
	}
	success = true
	return outPath, fi.Size(), nil
}

// ListBackups collects backups across all registered agents and merges KnownBackups.
func (m *Manager) ListBackups(ctx context.Context) (backups map[string]*ManagerBackup, agentErrors map[string]error) {
	m.agentsMu.RLock()
	agents := maps.Clone(m.agents)
	m.agentsMu.RUnlock()

	backups = map[string]*ManagerBackup{}
	agentErrors = map[string]error{}

	for agentID, ag := range agents {
		list, err := ag.ListBackups(ctx)
		if err != nil {
			agentErrors[agentID] = err
			continue
		}
		for _, ab := range list {
			mb, exists := backups[ab.BackupID]
			if !exists {
				kb, hasKnown := m.Known.Get(ab.BackupID)
				mb = &ManagerBackup{
					BaseBackup:     ab.BaseBackup,
					Agents:         map[string]AgentBackupStatus{},
					FailedAddons:   []AddonInfo{},
					FailedAgentIDs: []string{},
					FailedFolders:  []Folder{},
				}
				if hasKnown {
					mb.FailedAddons = kb.FailedAddons
					mb.FailedAgentIDs = kb.FailedAgentIDs
					mb.FailedFolders = kb.FailedFolders
				}
				backups[ab.BackupID] = mb
			}
			mb.Agents[agentID] = AgentBackupStatus{
				Protected: ab.Protected,
				Size:      ab.Size,
			}
		}
	}
	return backups, agentErrors
}

// GetBackup returns the merged ManagerBackup for backupID, or ErrBackupNotFound.
func (m *Manager) GetBackup(ctx context.Context, backupID string) (*ManagerBackup, error) {
	all, _ := m.ListBackups(ctx)
	mb, ok := all[backupID]
	if !ok {
		return nil, fmt.Errorf("%w: %s", ErrBackupNotFound, backupID)
	}
	return mb, nil
}

// DeleteBackup deletes backupID from the specified agents (or all agents if empty),
// removing KnownBackup metadata once no agent holds it.
func (m *Manager) DeleteBackup(ctx context.Context, backupID string, agentIDs []string) error {
	m.agentsMu.RLock()
	agents := maps.Clone(m.agents)
	m.agentsMu.RUnlock()

	targets := agentIDs
	if len(targets) == 0 {
		for id := range agents {
			targets = append(targets, id)
		}
	}
	slices.Sort(targets)

	var errs []error
	deletedAny := false
	for _, id := range targets {
		ag, ok := agents[id]
		if !ok {
			errs = append(errs, fmt.Errorf("%w: unknown agent %s", ErrBackupManager, id))
			continue
		}
		err := ag.DeleteBackup(ctx, backupID)
		if err != nil {
			if errors.Is(err, ErrBackupNotFound) && len(agentIDs) == 0 {
				continue
			}
			errs = append(errs, fmt.Errorf("%s: %w", id, err))
			continue
		}
		deletedAny = true
	}

	remaining, _ := m.ListBackups(ctx)
	if _, stillExists := remaining[backupID]; !stillExists {
		m.Known.Remove(backupID)
	}
	if !deletedAny && len(errs) == 0 && len(agentIDs) == 0 {
		return fmt.Errorf("%w: %s", ErrBackupNotFound, backupID)
	}
	return errors.Join(errs...)
}

// RestoreBackup validates backupID from agentID (password, version, full tar
// integrity) and prepares a RestoreInstruction. If applyNow is true, RestoreNow
// executes immediately with rollback protection; otherwise .HA_RESTORE is
// written for next startup.
func (m *Manager) RestoreBackup(ctx context.Context, backupID, agentID, password string, restoreHA, restoreDB, applyNow bool) error {
	if !restoreHA && !restoreDB {
		return fmt.Errorf("%w: Home Assistant or database must be included in restore", ErrBackupReaderWriter)
	}
	if agentID == "" {
		agentID = LocalAgentID
	}

	m.stateMu.Lock()
	if m.state != StateIdle {
		cur := m.state
		m.stateMu.Unlock()
		return fmt.Errorf("%w: backup manager busy (%s)", ErrBackupManager, cur)
	}
	m.state = StateRestoreBackup
	m.stateMu.Unlock()

	inProg := string(RestoreStateInProgress)
	m.emitEvent(ManagerEvent{ManagerState: StateRestoreBackup, State: &inProg})
	defer m.emitEvent(ManagerEvent{ManagerState: StateIdle})

	m.agentsMu.RLock()
	ag, hasAgent := m.agents[agentID]
	la, isLocal := m.localAgents[agentID]
	m.agentsMu.RUnlock()
	if !hasAgent {
		return fmt.Errorf("%w: invalid agent selected: %s", ErrBackupManager, agentID)
	}
	if _, err := ag.GetBackup(ctx, backupID); err != nil {
		return err
	}

	var path string
	removeAfter := false
	if isLocal {
		var err error
		path, err = la.BackupPath(backupID)
		if err != nil {
			return err
		}
	} else {
		if err := os.MkdirAll(m.tempDir, 0o755); err != nil {
			return err
		}
		tmpPath := filepath.Join(m.tempDir, backupID+".tar")
		rc, err := ag.DownloadBackup(ctx, backupID)
		if err != nil {
			return err
		}
		out, err := os.OpenFile(tmpPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
		if err != nil {
			_ = rc.Close()
			return err
		}
		_, copyErr := io.Copy(out, rc)
		closeOut := out.Close()
		closeIn := rc.Close()
		if copyErr != nil || closeOut != nil || closeIn != nil {
			_ = os.Remove(tmpPath)
			return errors.Join(copyErr, closeOut, closeIn)
		}
		path = tmpPath
		removeAfter = true
	}

	var pwPtr *string
	if password != "" {
		p := password
		pwPtr = &p
	}
	inst := RestoreInstruction{
		Path:                 path,
		Password:             pwPtr,
		RemoveAfterRestore:   removeAfter,
		RestoreDatabase:      restoreDB,
		RestoreHomeAssistant: restoreHA,
	}

	if applyNow {
		if err := RestoreNow(m.configDir, m.haVersion, inst); err != nil {
			writeRestoreResult(m.configDir, err)
			return err
		}
		writeRestoreResult(m.configDir, nil)
		if removeAfter {
			_ = os.Remove(path)
		}
		done := string(RestoreStateCompleted)
		m.emitEvent(ManagerEvent{ManagerState: StateRestoreBackup, State: &done})
		return nil
	}

	if err := WriteRestoreInstruction(m.configDir, m.haVersion, inst); err != nil {
		if removeAfter {
			_ = os.Remove(path)
		}
		return err
	}
	restarting := string(RestoreStateCoreRestart)
	m.emitEvent(ManagerEvent{ManagerState: StateRestoreBackup, State: &restarting})
	return nil
}
