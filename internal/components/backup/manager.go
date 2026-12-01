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
	"strings"
	"sync"
	"time"

	"github.com/gonzalop/hago/internal/compat"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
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
	Hass                  *core.Hass
	ConfigDir             string
	HAVersion             string
	InstanceID            string
	Recorder              RecorderLocker
	Issues                *registry.IssueRegistry
	Log                   *slog.Logger
	Now                   func() time.Time
	OnRestart             func()
	SecureTarVersion      int // 0 defaults to securetar.DefaultVersion (3)
	DisableScheduleJitter bool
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
	instanceID       string
	issues           *registry.IssueRegistry
	log              *slog.Logger
	now              func() time.Time
	onRestart        func()
	secureTarVersion int

	Store  *Store
	Config *ConfigManager
	Known  *KnownBackups

	stateMu          sync.Mutex
	state            ManagerState
	lastEvent        ManagerEvent
	lastActionEvent  *ManagerEvent
	lastUploadEvents map[string]ManagerEvent

	agentsMu    sync.RWMutex
	agents      map[string]Agent
	localAgents map[string]LocalAgent

	hooksMu sync.RWMutex
	hooks   []Hook

	subsMu  sync.Mutex
	nextSub int
	subs    map[int]func(ManagerEvent)

	platformSubsMu  sync.Mutex
	nextPlatformSub int
	platformSubs    map[int]func()

	schedMu                  sync.Mutex
	stopped                  bool
	scheduleJitterMax        time.Duration
	cancelSchedule           func()
	cancelDelete             func()
	cronSeed                 *time.Time
	nextAutoBackup           *time.Time
	nextAutoBackupAdditional bool

	bgWG sync.WaitGroup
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

	jitterMax := defaultBackupStartTimeJitter
	if o.DisableScheduleJitter {
		jitterMax = 0
	}

	store, cfg, known := NewStore(o.Hass)
	m := &Manager{
		hass:              o.Hass,
		configDir:         configDir,
		tempDir:           filepath.Join(configDir, TempBackupDirName),
		haVersion:         haVersion,
		instanceID:        o.InstanceID,
		issues:            o.Issues,
		log:               log,
		now:               nowFn,
		onRestart:         o.OnRestart,
		secureTarVersion:  stVer,
		Store:             store,
		Config:            cfg,
		Known:             known,
		state:             StateIdle,
		lastEvent:         ManagerEvent{ManagerState: StateIdle},
		lastUploadEvents:  map[string]ManagerEvent{},
		agents:            map[string]Agent{},
		localAgents:       map[string]LocalAgent{},
		subs:              map[int]func(ManagerEvent){},
		platformSubs:      map[int]func(){},
		scheduleJitterMax: jitterMax,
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

// Load reads persisted backup config and known backup metadata from .storage/backup,
// consumes any .HA_RESTORE_RESULT marker left by pre-startup restore, and applies
// retention and schedule timers.
func (m *Manager) Load() error {
	if err := m.Store.Load(); err != nil {
		return err
	}
	m.validateConfig()
	if res, err := ReadRestoreResult(m.configDir); err == nil && res != nil {
		_ = os.Remove(filepath.Join(m.configDir, RestoreResultFile))
		m.stateMu.Lock()
		if res.Success {
			st := string(RestoreStateCompleted)
			ev := ManagerEvent{ManagerState: StateRestoreBackup, State: &st}
			m.lastActionEvent = &ev
		} else {
			st := string(RestoreStateFailed)
			reason := "unknown_error"
			if res.ErrorType != nil && *res.ErrorType != "" {
				reason = *res.ErrorType
			}
			ev := ManagerEvent{ManagerState: StateRestoreBackup, Reason: &reason, State: &st}
			m.lastActionEvent = &ev
		}
		m.stateMu.Unlock()
	}
	m.applyRetention()
	m.applySchedule()
	m.CheckUnavailableAgents()
	return nil
}

// validateConfig is CoreBackupReaderWriter.async_validate_config: settings
// restored from a supervisor install drop apps, folders and the hassio
// agents (hassio.local becomes backup.local).
func (m *Manager) validateConfig() {
	cb := m.Config.Data().CreateBackup
	hassio := func(id string) bool { return strings.HasPrefix(id, "hassio.") }
	if len(cb.IncludeAddons) == 0 && !cb.IncludeAllAddons && len(cb.IncludeFolders) == 0 &&
		!slices.ContainsFunc(cb.AgentIDs, hassio) {
		m.log.Debug("Backup settings don't need to be adjusted")
		return
	}
	m.log.Info("Adjusting backup settings to not include addons, folders or supervisor locations")
	agents := slices.DeleteFunc(slices.Clone(cb.AgentIDs), hassio)
	if !slices.Contains(agents, LocalAgentID) && slices.Contains(cb.AgentIDs, "hassio.local") {
		agents = append([]string{LocalAgentID}, agents...)
	}
	m.Config.Update(func(c *ConfigData) {
		c.CreateBackup.AgentIDs = agents
		c.CreateBackup.IncludeAddons = nil
		c.CreateBackup.IncludeAllAddons = false
		c.CreateBackup.IncludeFolders = nil
	})
}

// Stop stops background schedule/retention timers and waits for in-flight backup tasks.
func (m *Manager) Stop() {
	m.StopTimers()
	m.bgWG.Wait()
}

// State returns the current manager state.
func (m *Manager) State() ManagerState {
	m.stateMu.Lock()
	defer m.stateMu.Unlock()
	return m.state
}

// LastEvent returns the most recent non-upload manager state event.
func (m *Manager) LastEvent() ManagerEvent {
	m.stateMu.Lock()
	defer m.stateMu.Unlock()
	return m.lastEvent
}

// LastActionEvent returns the most recent non-idle backup action event, if any.
func (m *Manager) LastActionEvent() *ManagerEvent {
	m.stateMu.Lock()
	defer m.stateMu.Unlock()
	if m.lastActionEvent == nil {
		return nil
	}
	cp := *m.lastActionEvent
	return &cp
}

// LastUploadEvents returns a copy of current per-agent upload progress events.
func (m *Manager) LastUploadEvents() map[string]ManagerEvent {
	m.stateMu.Lock()
	defer m.stateMu.Unlock()
	return maps.Clone(m.lastUploadEvents)
}

// SubscribePlatformEvents registers a callback invoked whenever coordinator/entity
// data derived from backup manager state/config may have changed.
func (m *Manager) SubscribePlatformEvents(fn func()) (cancel func()) {
	m.platformSubsMu.Lock()
	m.nextPlatformSub++
	id := m.nextPlatformSub
	m.platformSubs[id] = fn
	m.platformSubsMu.Unlock()
	return func() {
		m.platformSubsMu.Lock()
		delete(m.platformSubs, id)
		m.platformSubsMu.Unlock()
	}
}

func (m *Manager) notifyPlatformSubscribers() {
	m.platformSubsMu.Lock()
	fns := make([]func(), 0, len(m.platformSubs))
	for _, fn := range m.platformSubs {
		fns = append(fns, fn)
	}
	m.platformSubsMu.Unlock()
	for _, fn := range fns {
		fn()
	}
}

// UpdateConfig mutates persistent backup config, re-applies retention and schedule
// rules, refreshes agent availability issues, and notifies entity subscribers.
func (m *Manager) UpdateConfig(fn func(*ConfigData)) {
	m.Config.Update(fn)
	m.applyRetention()
	m.applySchedule()
	m.CheckUnavailableAgents()
	m.notifyPlatformSubscribers()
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
	if ev.AgentID != nil {
		m.lastUploadEvents[*ev.AgentID] = ev
	} else {
		m.state = ev.ManagerState
		m.lastEvent = ev
		if ev.ManagerState == StateIdle || ev.ManagerState == StateBlocked {
			clear(m.lastUploadEvents)
		} else {
			cp := ev
			m.lastActionEvent = &cp
		}
	}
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
	if ev.AgentID == nil {
		m.notifyPlatformSubscribers()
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

type preparedCreate struct {
	params            CreateBackupParams
	now               time.Time
	availableAgents   []string
	unavailableAgents []string
	agentProtected    map[string]bool
	agentBackup       AgentBackup
	password          string
}

func (m *Manager) prepareCreateBackup(p CreateBackupParams) (*preparedCreate, error) {
	if len(p.IncludeAddons) > 0 || p.IncludeAllAddons || len(p.IncludeFolders) > 0 {
		return nil, fmt.Errorf("%w: addons and folders are not supported by core backup", ErrBackupReaderWriter)
	}
	if !p.IncludeHomeAssistant {
		return nil, fmt.Errorf("%w: Home Assistant must be included in backup", ErrBackupReaderWriter)
	}

	reqAgents := p.AgentIDs
	if len(reqAgents) == 0 {
		reqAgents = []string{LocalAgentID}
	}

	m.agentsMu.RLock()
	agentsSnap := maps.Clone(m.agents)
	m.agentsMu.RUnlock()

	var available, unavailable []string
	for _, id := range reqAgents {
		if _, ok := agentsSnap[id]; ok {
			available = append(available, id)
		} else {
			unavailable = append(unavailable, id)
		}
	}
	if len(available) == 0 {
		return nil, fmt.Errorf("%w: at least one available backup agent must be selected, got %v", ErrBackupManager, reqAgents)
	}

	m.stateMu.Lock()
	if m.state != StateIdle {
		cur := m.state
		m.stateMu.Unlock()
		return nil, fmt.Errorf("%w: backup manager busy (%s)", ErrBackupManager, cur)
	}
	m.state = StateCreateBackup
	m.stateMu.Unlock()

	now := m.now()
	if p.WithAutomaticSettings {
		attempted := now.Format(time.RFC3339Nano)
		m.Config.Update(func(d *ConfigData) {
			d.LastAttemptedAutomaticBackup = &attempted
		})
	}

	inProg := string(CreateStateInProgress)
	m.emitEvent(ManagerEvent{ManagerState: StateCreateBackup, State: &inProg})

	failBeforeRun := func(reason string) {
		failState := string(CreateStateFailed)
		m.emitEvent(ManagerEvent{ManagerState: StateCreateBackup, Reason: &reason, State: &failState})
		m.emitEvent(ManagerEvent{ManagerState: StateIdle})
		if p.WithAutomaticSettings {
			m.createAutomaticBackupFailedIssue("automatic_backup_failed_create", nil)
		}
	}

	name := strings.TrimSpace(p.Name)
	if name == "" {
		kind := "Custom"
		if p.WithAutomaticSettings {
			kind = "Automatic"
		}
		name = kind + " backup " + m.haVersion
	}
	if err := ValidateSafeName(name); err != nil {
		failBeforeRun("invalid_backup_filename")
		return nil, err
	}

	dateStr := now.Format(time.RFC3339Nano)
	backupID := GenerateBackupID(dateStr, name)

	password := p.Password
	agentProtected := make(map[string]bool, len(available))
	for _, id := range available {
		prot := password != ""
		if p.WithAutomaticSettings && prot {
			prot = m.Config.AgentProtected(id)
		}
		agentProtected[id] = prot
	}
	isProtected := password != ""

	extra := map[string]any{}
	maps.Copy(extra, p.ExtraMetadata)
	if m.instanceID != "" {
		extra["instance_id"] = m.instanceID
	}
	extra["with_automatic_settings"] = p.WithAutomaticSettings

	haVer := m.haVersion
	return &preparedCreate{
		params:            p,
		now:               now,
		availableAgents:   available,
		unavailableAgents: unavailable,
		agentProtected:    agentProtected,
		password:          password,
		agentBackup: AgentBackup{
			BaseBackup: BaseBackup{
				Addons:                []AddonInfo{},
				BackupID:              backupID,
				Date:                  dateStr,
				DatabaseIncluded:      p.IncludeDatabase,
				ExtraMetadata:         extra,
				Folders:               []Folder{},
				HomeAssistantIncluded: true,
				HomeAssistantVersion:  &haVer,
				Name:                  name,
			},
			Protected: isProtected,
		},
	}, nil
}

func (m *Manager) finishCreateBackup(ctx context.Context, prep *preparedCreate) (*ManagerBackup, error) {
	inProg := string(CreateStateInProgress)
	stageHA := string(CreateStageHomeAssistant)
	stageFinish := string(CreateStageFinishingFile)
	stageUpload := string(CreateStageUploadToAgents)
	doneState := string(CreateStateCompleted)
	failState := string(CreateStateFailed)

	defer m.emitEvent(ManagerEvent{ManagerState: StateIdle})

	failEvent := func(reason string) {
		m.emitEvent(ManagerEvent{
			ManagerState: StateCreateBackup,
			Reason:       &reason,
			State:        &failState,
		})
	}

	agentBackup := prep.agentBackup
	backupID := agentBackup.BackupID

	m.agentsMu.RLock()
	localAgent, hasLocalAgent := m.localAgents[LocalAgentID]
	agentsSnap := maps.Clone(m.agents)
	m.agentsMu.RUnlock()

	wantLocal := slices.Contains(prep.availableAgents, LocalAgentID)
	localProtected := prep.agentProtected[LocalAgentID]
	var localPath string
	if wantLocal && hasLocalAgent {
		var err error
		localPath, err = localAgent.NewBackupPath(agentBackup)
		if err != nil {
			failEvent("invalid_backup_filename")
			if prep.params.WithAutomaticSettings {
				m.createAutomaticBackupFailedIssue("automatic_backup_failed_create", nil)
			}
			return nil, err
		}
	}

	var needProtected, needUnprotected bool
	for _, id := range prep.availableAgents {
		if prep.agentProtected[id] {
			needProtected = true
		} else {
			needUnprotected = true
		}
	}

	m.emitEvent(ManagerEvent{ManagerState: StateCreateBackup, Stage: &stageHA, State: &inProg})

	type builtArchive struct {
		backup AgentBackup
		path   string
		size   int64
	}
	registeredLocal := false
	buildArchive := func(protected bool) (*builtArchive, error) {
		ab := agentBackup
		ab.Protected = protected
		pw := ""
		if protected {
			pw = prep.password
		}
		dstPath := ""
		if localPath != "" && wantLocal && hasLocalAgent && localProtected == protected {
			dstPath = localPath
		}
		p, sz, err := m.writeBackupTar(ctx, &ab, dstPath, pw, prep.now)
		if err != nil {
			failEvent("backup_reader_writer_error")
			if prep.params.WithAutomaticSettings {
				m.createAutomaticBackupFailedIssue("automatic_backup_failed_create", nil)
			}
			return nil, err
		}
		ab.Size = sz
		return &builtArchive{backup: ab, path: p, size: sz}, nil
	}

	var protArch, plainArch *builtArchive
	if needProtected {
		var err error
		protArch, err = buildArchive(true)
		if err != nil {
			return nil, err
		}
		defer func() {
			if protArch.path != localPath || !registeredLocal {
				_ = os.Remove(protArch.path)
			}
		}()
	}
	if needUnprotected {
		var err error
		plainArch, err = buildArchive(false)
		if err != nil {
			return nil, err
		}
		defer func() {
			if plainArch.path != localPath || !registeredLocal {
				_ = os.Remove(plainArch.path)
			}
		}()
	}

	archiveFor := func(protected bool) *builtArchive {
		if protected {
			return protArch
		}
		return plainArch
	}

	primaryArch := protArch
	if primaryArch == nil {
		primaryArch = plainArch
	}
	if localPath != "" && wantLocal && hasLocalAgent {
		primaryArch = archiveFor(localProtected)
	}
	size := primaryArch.size

	m.emitEvent(ManagerEvent{ManagerState: StateCreateBackup, Stage: &stageFinish, State: &inProg})
	if localPath != "" && wantLocal && hasLocalAgent {
		localArch := archiveFor(localProtected)
		localAgent.RegisterExisting(localArch.backup, localPath)
		registeredLocal = true
	}

	m.emitEvent(ManagerEvent{ManagerState: StateCreateBackup, Stage: &stageUpload, State: &inProg})

	agentStatus := map[string]AgentBackupStatus{}
	failedAgents := append([]string(nil), prep.unavailableAgents...)
	var uploadErrs []error

	for _, id := range prep.availableAgents {
		ag, ok := agentsSnap[id]
		if !ok {
			failedAgents = append(failedAgents, id)
			continue
		}
		arch := archiveFor(prep.agentProtected[id])
		if id == LocalAgentID && localPath != "" {
			agentStatus[id] = AgentBackupStatus{Protected: arch.backup.Protected, Size: arch.size}
			continue
		}
		srcPath := arch.path
		err := ag.UploadBackup(ctx, arch.backup, func(context.Context) (io.ReadCloser, error) {
			return os.Open(srcPath)
		}, nil)
		if err != nil {
			failedAgents = append(failedAgents, id)
			uploadErrs = append(uploadErrs, fmt.Errorf("%s: %w", id, err))
			continue
		}
		agentStatus[id] = AgentBackupStatus{Protected: arch.backup.Protected, Size: arch.size}
	}

	if len(agentStatus) == 0 && len(uploadErrs) > 0 {
		failEvent("upload_failed")
		if prep.params.WithAutomaticSettings {
			m.createAutomaticBackupFailedIssue("automatic_backup_failed_upload_agents", pyval.DictOf("failed_agents", strings.Join(failedAgents, ", ")))
		}
		return nil, errors.Join(uploadErrs...)
	}

	m.Known.Add(KnownBackup{
		BackupID:       backupID,
		FailedAddons:   []AddonInfo{},
		FailedAgentIDs: failedAgents,
		FailedFolders:  []Folder{},
	})

	if len(uploadErrs) == 0 && prep.params.WithAutomaticSettings {
		completedAt := m.now().Format(time.RFC3339Nano)
		sz := size
		m.Config.Update(func(d *ConfigData) {
			d.LastCompletedAutomaticBackup = &completedAt
			d.LastCompletedAutomaticBackupSize = &sz
		})
	} else if len(failedAgents) > 0 && prep.params.WithAutomaticSettings {
		m.createAutomaticBackupFailedIssue("automatic_backup_failed_upload_agents", pyval.DictOf("failed_agents", strings.Join(failedAgents, ", ")))
	}

	_ = m.DeleteBackupsExceedingConfiguredCount(ctx)

	autoFlag := prep.params.WithAutomaticSettings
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

// CreateBackup generates a Core backup, stores/uploads it to agentIDs (defaulting
// to backup.local when empty), updates KnownBackups, and returns the result.
func (m *Manager) CreateBackup(ctx context.Context, p CreateBackupParams) (*ManagerBackup, error) {
	prep, err := m.prepareCreateBackup(p)
	if err != nil {
		return nil, err
	}
	return m.finishCreateBackup(ctx, prep)
}

// InitiateBackup starts asynchronous backup generation (for backup/generate) and
// returns the NewBackup job identifier immediately while progress streams via events.
func (m *Manager) InitiateBackup(p CreateBackupParams) (*NewBackup, error) {
	prep, err := m.prepareCreateBackup(p)
	if err != nil {
		return nil, err
	}
	m.bgWG.Go(func() {
		if _, err := m.finishCreateBackup(context.Background(), prep); err != nil {
			m.log.Error("Error creating backup", "error", err)
		}
	})
	return &NewBackup{BackupJobID: prep.agentBackup.BackupID}, nil
}

// CreateAutomaticBackup creates a backup using stored CreateBackup configuration.
func (m *Manager) CreateAutomaticBackup(ctx context.Context) (*ManagerBackup, error) {
	cfg := m.Config.Data().CreateBackup
	name := ""
	if cfg.Name != nil {
		name = *cfg.Name
	}
	pw := ""
	if cfg.Password != nil {
		pw = *cfg.Password
	}
	return m.CreateBackup(ctx, CreateBackupParams{
		AgentIDs:              cfg.AgentIDs,
		IncludeAddons:         cfg.IncludeAddons,
		IncludeAllAddons:      cfg.IncludeAllAddons,
		IncludeDatabase:       cfg.IncludeDatabase,
		IncludeFolders:        cfg.IncludeFolders,
		IncludeHomeAssistant:  true,
		Name:                  name,
		Password:              pw,
		WithAutomaticSettings: true,
	})
}

// InitiateAutomaticBackup starts asynchronous backup generation using stored CreateBackup configuration.
func (m *Manager) InitiateAutomaticBackup() (*NewBackup, error) {
	cfg := m.Config.Data().CreateBackup
	name := ""
	if cfg.Name != nil {
		name = *cfg.Name
	}
	pw := ""
	if cfg.Password != nil {
		pw = *cfg.Password
	}
	return m.InitiateBackup(CreateBackupParams{
		AgentIDs:              cfg.AgentIDs,
		IncludeAddons:         cfg.IncludeAddons,
		IncludeAllAddons:      cfg.IncludeAllAddons,
		IncludeDatabase:       cfg.IncludeDatabase,
		IncludeFolders:        cfg.IncludeFolders,
		IncludeHomeAssistant:  true,
		Name:                  name,
		Password:              pw,
		WithAutomaticSettings: true,
	})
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
				var autoPtr *bool
				instMatch := m.instanceID == ""
				if m.instanceID != "" {
					if inst, ok := ab.ExtraMetadata["instance_id"].(string); ok && inst == m.instanceID {
						instMatch = true
					}
				}
				if instMatch {
					if bVal, ok := ab.ExtraMetadata["with_automatic_settings"].(bool); ok {
						v := bVal
						autoPtr = &v
					}
				}
				mb = &ManagerBackup{
					BaseBackup:            ab.BaseBackup,
					Agents:                map[string]AgentBackupStatus{},
					FailedAddons:          []AddonInfo{},
					FailedAgentIDs:        []string{},
					FailedFolders:         []Folder{},
					WithAutomaticSettings: autoPtr,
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

// GetBackupWithErrors matches HA's async_get_backup, returning (nil, agentErrors)
// if backupID is missing rather than returning BackupNotFound.
func (m *Manager) GetBackupWithErrors(ctx context.Context, backupID string) (*ManagerBackup, map[string]error) {
	all, agentErrors := m.ListBackups(ctx)
	return all[backupID], agentErrors
}

// DeleteBackupWithErrors deletes backupID across agents and returns per-agent
// errors (ignoring ErrBackupNotFound) matching HA's async_delete_backup.
func (m *Manager) DeleteBackupWithErrors(ctx context.Context, backupID string, agentIDs []string) map[string]error {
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

	agentErrors := map[string]error{}
	for _, id := range targets {
		ag, ok := agents[id]
		if !ok {
			continue
		}
		if err := ag.DeleteBackup(ctx, backupID); err != nil && !errors.Is(err, ErrBackupNotFound) {
			agentErrors[id] = err
		}
	}
	remaining, _ := m.ListBackups(ctx)
	if _, stillExists := remaining[backupID]; !stillExists {
		m.Known.Remove(backupID)
	}
	return agentErrors
}

// DeleteBackup deletes backupID from the specified agents (or all agents if empty),
// removing KnownBackup metadata once no agent holds it.
func (m *Manager) DeleteBackup(ctx context.Context, backupID string, agentIDs []string) error {
	err := m.deleteBackupFromAgents(ctx, backupID, agentIDs)
	remaining, _ := m.ListBackups(ctx)
	if _, stillExists := remaining[backupID]; !stillExists {
		m.Known.Remove(backupID)
	}
	return err
}

func (m *Manager) deleteBackupFromAgents(ctx context.Context, backupID string, agentIDs []string) error {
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

	fail := func(err error) error {
		reason := "unknown_error"
		switch {
		case errors.Is(err, ErrIncorrectPassword):
			reason = "incorrect_password"
		case errors.Is(err, ErrBackupNotFound):
			reason = "backup_not_found"
		}
		failed := string(RestoreStateFailed)
		m.emitEvent(ManagerEvent{ManagerState: StateRestoreBackup, Reason: &reason, State: &failed})
		return err
	}

	m.agentsMu.RLock()
	ag, hasAgent := m.agents[agentID]
	la, isLocal := m.localAgents[agentID]
	m.agentsMu.RUnlock()
	if !hasAgent {
		return fail(fmt.Errorf("%w: invalid agent selected: %s", ErrBackupManager, agentID))
	}
	if _, err := ag.GetBackup(ctx, backupID); err != nil {
		return fail(err)
	}

	var path string
	removeAfter := false
	if isLocal {
		var err error
		path, err = la.BackupPath(backupID)
		if err != nil {
			return fail(err)
		}
	} else {
		if err := os.MkdirAll(m.tempDir, 0o755); err != nil {
			return fail(err)
		}
		rc, err := ag.DownloadBackup(ctx, backupID)
		if err != nil {
			return fail(err)
		}
		out, err := os.CreateTemp(m.tempDir, ".restore-*.tar")
		if err != nil {
			_ = rc.Close()
			return fail(err)
		}
		tmpPath := out.Name()
		_, copyErr := io.Copy(out, rc)
		closeOut := out.Close()
		closeIn := rc.Close()
		if copyErr != nil || closeOut != nil || closeIn != nil {
			_ = os.Remove(tmpPath)
			return fail(errors.Join(copyErr, closeOut, closeIn))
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
		if removeAfter {
			defer func() { _ = os.Remove(path) }()
		}
		if err := RestoreNow(m.configDir, m.haVersion, inst); err != nil {
			writeRestoreResult(m.configDir, err)
			return fail(err)
		}
		writeRestoreResult(m.configDir, nil)
		done := string(RestoreStateCompleted)
		m.emitEvent(ManagerEvent{ManagerState: StateRestoreBackup, State: &done})
		return nil
	}

	if err := WriteRestoreInstruction(m.configDir, m.haVersion, inst); err != nil {
		if removeAfter {
			_ = os.Remove(path)
		}
		return fail(err)
	}
	restarting := string(RestoreStateCoreRestart)
	m.emitEvent(ManagerEvent{ManagerState: StateRestoreBackup, State: &restarting})
	if m.onRestart != nil {
		m.onRestart()
	}
	return nil
}

// CanDecryptOnDownload checks whether password decrypts backupID on agentID and
// supports streaming decryption (SecureTar v2/v3).
func (m *Manager) CanDecryptOnDownload(ctx context.Context, backupID, agentID, password string) error {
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
	var r io.ReadCloser
	var err error
	if isLocal {
		p, err := la.BackupPath(backupID)
		if err != nil {
			return err
		}
		r, err = os.Open(p)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return fmt.Errorf("%w: %s", ErrBackupNotFound, backupID)
			}
			return err
		}
	} else {
		r, err = ag.DownloadBackup(ctx, backupID)
		if err != nil {
			return err
		}
	}
	defer func() { _ = r.Close() }()
	return ValidatePasswordStream(r, password)
}

// OpenBackupDownload returns metadata and either a local file path or streaming reader
// for downloading backupID from agentID.
func (m *Manager) OpenBackupDownload(ctx context.Context, backupID, agentID string) (AgentBackup, io.ReadCloser, bool, string, error) {
	m.agentsMu.RLock()
	ag, hasAgent := m.agents[agentID]
	la, isLocal := m.localAgents[agentID]
	m.agentsMu.RUnlock()
	if !hasAgent {
		return AgentBackup{}, nil, false, "", fmt.Errorf("%w: invalid agent selected: %s", ErrBackupManager, agentID)
	}
	meta, err := ag.GetBackup(ctx, backupID)
	if err != nil {
		return AgentBackup{}, nil, false, "", err
	}
	if isLocal {
		p, err := la.BackupPath(backupID)
		if err != nil {
			return AgentBackup{}, nil, false, "", err
		}
		return meta, nil, true, p, nil
	}
	rc, err := ag.DownloadBackup(ctx, backupID)
	if err != nil {
		return AgentBackup{}, nil, false, "", err
	}
	return meta, rc, false, "", nil
}

// ReceiveBackup validates and stores an uploaded backup archive across agentIDs.
func (m *Manager) ReceiveBackup(ctx context.Context, agentIDs []string, filename string, r io.Reader) (string, error) {
	if len(agentIDs) == 0 {
		return "", fmt.Errorf("%w: at least one agent_id is required", ErrBackupManager)
	}
	if filename == "" {
		filename = "backup.tar"
	}
	if strings.ContainsAny(filename, `/\`) || filename == ".." || filename == "." {
		return "", fmt.Errorf("%w: %s", ErrInvalidBackupFilename, filename)
	}

	m.stateMu.Lock()
	if m.state != StateIdle {
		cur := m.state
		m.stateMu.Unlock()
		return "", fmt.Errorf("%w: backup manager busy (%s)", ErrBackupManager, cur)
	}
	m.state = StateReceiveBackup
	m.stateMu.Unlock()

	inProg := string(ReceiveStateInProgress)
	stageRecv := string(ReceiveStageReceiveFile)
	stageUpload := string(ReceiveStageUploadToAgents)
	doneState := string(ReceiveStateCompleted)
	failState := string(ReceiveStateFailed)

	m.emitEvent(ManagerEvent{ManagerState: StateReceiveBackup, State: &inProg})
	defer m.emitEvent(ManagerEvent{ManagerState: StateIdle})

	fail := func(reason string, err error) (string, error) {
		m.emitEvent(ManagerEvent{ManagerState: StateReceiveBackup, Reason: &reason, State: &failState})
		return "", err
	}

	m.emitEvent(ManagerEvent{ManagerState: StateReceiveBackup, Stage: &stageRecv, State: &inProg})

	if err := os.MkdirAll(m.tempDir, 0o755); err != nil {
		return fail("unknown_error", err)
	}
	tmp, err := os.CreateTemp(m.tempDir, ".upload-*.tar")
	if err != nil {
		return fail("unknown_error", err)
	}
	tmpPath := tmp.Name()
	keepTmp := false
	defer func() {
		_ = tmp.Close()
		if !keepTmp {
			_ = os.Remove(tmpPath)
		}
	}()

	if _, err := io.Copy(tmp, r); err != nil {
		return fail("unknown_error", err)
	}
	if err := tmp.Close(); err != nil {
		return fail("unknown_error", err)
	}

	ab, err := ReadBackup(tmpPath)
	if err != nil {
		return fail("invalid_backup_filename", err)
	}

	m.emitEvent(ManagerEvent{ManagerState: StateReceiveBackup, Stage: &stageUpload, State: &inProg})

	m.agentsMu.RLock()
	agentsSnap := maps.Clone(m.agents)
	localAgent, hasLocalAgent := m.localAgents[LocalAgentID]
	m.agentsMu.RUnlock()

	var failedAgents []string
	succeeded := 0
	var finalPath = tmpPath
	wantLocal := slices.Contains(agentIDs, LocalAgentID)
	if wantLocal && hasLocalAgent {
		dest, err := localAgent.NewBackupPath(ab)
		if err != nil {
			return fail("invalid_backup_filename", err)
		}
		if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
			return fail("unknown_error", err)
		}
		if err := os.Rename(tmpPath, dest); err != nil {
			return fail("unknown_error", err)
		}
		localAgent.RegisterExisting(ab, dest)
		finalPath = dest
		keepTmp = true
		succeeded++
	}

	for _, id := range agentIDs {
		if id == LocalAgentID && wantLocal && hasLocalAgent {
			continue
		}
		ag, ok := agentsSnap[id]
		if !ok {
			failedAgents = append(failedAgents, id)
			continue
		}
		if err := ag.UploadBackup(ctx, ab, func(context.Context) (io.ReadCloser, error) {
			return os.Open(finalPath)
		}, nil); err != nil {
			failedAgents = append(failedAgents, id)
			continue
		}
		succeeded++
	}

	if succeeded == 0 {
		return fail("unknown_error", fmt.Errorf("%w: upload failed on all selected agents", ErrBackupManager))
	}

	m.Known.Add(KnownBackup{
		BackupID:       ab.BackupID,
		FailedAddons:   []AddonInfo{},
		FailedAgentIDs: failedAgents,
		FailedFolders:  []Folder{},
	})

	m.emitEvent(ManagerEvent{ManagerState: StateReceiveBackup, State: &doneState})
	return ab.BackupID, nil
}
