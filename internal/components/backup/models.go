// Package backup implements Home Assistant Core backup management,
// local storage, .storage/backup persistence, recorder lock coordination,
// and atomic pre-validated restore on top of internal/securetar.
package backup

import (
	"encoding/json"
	"errors"
	"path"
	"strings"
)

const (
	// Domain is the Home Assistant backup integration domain.
	Domain = "backup"

	// LocalAgentID is the agent ID of the built-in local backup agent.
	LocalAgentID = Domain + ".local"

	// BackupDirName is the directory under ConfigDir where local backups live.
	BackupDirName = "backups"

	// TempBackupDirName is the staging directory under ConfigDir.
	TempBackupDirName = "tmp_backups"

	// RestoreInstructionFile is written in ConfigDir for restart-time restores.
	RestoreInstructionFile = ".HA_RESTORE"

	// RestoreResultFile records the outcome of the last restore attempt.
	RestoreResultFile = ".HA_RESTORE_RESULT"

	// DefaultDBFile is the SQLite database filename preserved when database
	// restore is unchecked.
	DefaultDBFile = "home-assistant_v2.db"
)

// ExcludeFromBackup matches upstream EXCLUDE_FROM_BACKUP (paths relative to data/).
var ExcludeFromBackup = []string{
	"**/__pycache__/*",
	"**/.DS_Store",
	".HA_RESTORE",
	// Reading a live -shm in this process drops SQLite's locks on it (SIGBUS).
	"**/*.db-shm",
	"*.log.*",
	"*.log",
	"backups/*.tar",
	"tmp_backups/*.tar",
	"OZW_Log.txt",
	"tts/*",
	".cache/*",
}

// ExcludeDatabaseFromBackup matches upstream EXCLUDE_DATABASE_FROM_BACKUP.
var ExcludeDatabaseFromBackup = []string{
	"**/home-assistant_v2.db",
	"**/home-assistant_v2.db-wal",
}

// Folder identifies an optional backup folder (used in Supervisor backups and
// metadata round-tripping).
type Folder string

const (
	// FolderShare is the Home Assistant share folder.
	FolderShare Folder = "share"
	// FolderAddons is the local add-ons folder.
	FolderAddons Folder = "addons/local"
	// FolderSSL is the SSL certificates folder.
	FolderSSL Folder = "ssl"
	// FolderMedia is the media folder.
	FolderMedia Folder = "media"
)

// UnmarshalJSON maps newer Supervisor's "apps/local" folder name to FolderAddons.
func (f *Folder) UnmarshalJSON(data []byte) error {
	var s string
	if err := json.Unmarshal(data, &s); err != nil {
		return err
	}
	if s == "apps/local" {
		*f = FolderAddons
		return nil
	}
	*f = Folder(s)
	return nil
}

// AddonInfo holds add-on metadata stored inside backup.json and .storage/backup.
type AddonInfo struct {
	Name    *string `json:"name"`
	Slug    string  `json:"slug"`
	Version *string `json:"version"`
}

// BaseBackup contains fields shared across AgentBackup and ManagerBackup.
type BaseBackup struct {
	Addons                []AddonInfo    `json:"addons"`
	BackupID              string         `json:"backup_id"`
	Date                  string         `json:"date"`
	DatabaseIncluded      bool           `json:"database_included"`
	ExtraMetadata         map[string]any `json:"extra_metadata"`
	Folders               []Folder       `json:"folders"`
	HomeAssistantIncluded bool           `json:"homeassistant_included"`
	HomeAssistantVersion  *string        `json:"homeassistant_version"`
	Name                  string         `json:"name"`
}

// AgentBackup is the per-agent metadata returned by a BackupAgent.
type AgentBackup struct {
	BaseBackup
	Protected bool  `json:"protected"`
	Size      int64 `json:"size"`
}

// AgentBackupStatus stores agent-specific protected flag and archive size.
type AgentBackupStatus struct {
	Protected bool  `json:"protected"`
	Size      int64 `json:"size"`
}

// ManagerBackup merges per-agent status with KnownBackup failure records.
type ManagerBackup struct {
	BaseBackup
	Agents                map[string]AgentBackupStatus `json:"agents"`
	FailedAddons          []AddonInfo                  `json:"failed_addons"`
	FailedAgentIDs        []string                     `json:"failed_agent_ids"`
	FailedFolders         []Folder                     `json:"failed_folders"`
	WithAutomaticSettings *bool                        `json:"with_automatic_settings"`
}

// ManagerState represents BackupManagerState.
type ManagerState string

// Backup manager state values matching BackupManagerState.
const (
	StateIdle          ManagerState = "idle"
	StateCreateBackup  ManagerState = "create_backup"
	StateBlocked       ManagerState = "blocked"
	StateReceiveBackup ManagerState = "receive_backup"
	StateRestoreBackup ManagerState = "restore_backup"
)

// CreateStage matches CreateBackupStage.
type CreateStage string

// Create backup stage values.
const (
	CreateStageFinishingFile  CreateStage = "finishing_file"
	CreateStageHomeAssistant  CreateStage = "home_assistant"
	CreateStageUploadToAgents CreateStage = "upload_to_agents"
)

// NewBackup is returned by InitiateBackup / backup/generate.
type NewBackup struct {
	BackupJobID string `json:"backup_job_id"`
}

// CreateState matches CreateBackupState.
type CreateState string

// Create backup state values.
const (
	CreateStateCompleted  CreateState = "completed"
	CreateStateFailed     CreateState = "failed"
	CreateStateInProgress CreateState = "in_progress"
)

// ReceiveStage matches ReceiveBackupStage.
type ReceiveStage string

// Receive backup stage values.
const (
	ReceiveStageReceiveFile    ReceiveStage = "receive_file"
	ReceiveStageUploadToAgents ReceiveStage = "upload_to_agents"
)

// ReceiveState matches ReceiveBackupState.
type ReceiveState string

// Receive backup state values.
const (
	ReceiveStateCompleted  ReceiveState = "completed"
	ReceiveStateFailed     ReceiveState = "failed"
	ReceiveStateInProgress ReceiveState = "in_progress"
)

// RestoreStage matches RestoreBackupStage.
type RestoreStage string

// Restore backup stage values.
const (
	RestoreStageCheckHomeAssistant RestoreStage = "check_home_assistant"
	RestoreStageDownloadFromAgent  RestoreStage = "download_from_agent"
	RestoreStageHomeAssistant      RestoreStage = "home_assistant"
)

// RestoreState matches RestoreBackupState.
type RestoreState string

// Restore backup state values.
const (
	RestoreStateCompleted   RestoreState = "completed"
	RestoreStateCoreRestart RestoreState = "core_restart"
	RestoreStateFailed      RestoreState = "failed"
	RestoreStateInProgress  RestoreState = "in_progress"
)

// ManagerEvent represents a state transition broadcast to backup listeners.
type ManagerEvent struct {
	ManagerState  ManagerState `json:"manager_state"`
	Reason        *string      `json:"reason,omitempty"`
	Stage         *string      `json:"stage,omitempty"`
	State         *string      `json:"state,omitempty"`
	AgentID       *string      `json:"agent_id,omitempty"`
	UploadedBytes *int64       `json:"uploaded_bytes,omitempty"`
	TotalBytes    *int64       `json:"total_bytes,omitempty"`
}

// Sentinel backup error values matching Home Assistant's backup exception hierarchy.
var (
	ErrBackup                        = errors.New("backup error")
	ErrBackupAgent                   = errors.New("backup agent error")
	ErrBackupManager                 = errors.New("backup manager error")
	ErrBackupReaderWriter            = errors.New("backup reader/writer error")
	ErrInvalidBackupFilename         = errors.New("invalid backup filename")
	ErrBackupNotFound                = errors.New("backup not found")
	ErrIncorrectPassword             = errors.New("incorrect password")
	ErrDecryptOnDownloadNotSupported = errors.New("decrypt on download not supported")
	ErrUnsupportedVersion            = errors.New("unsupported backup version")
	ErrPreBackupFailed               = errors.New("pre-backup actions failed")
	ErrPostBackupFailed              = errors.New("post-backup actions failed")
)

// IsExcluded reports whether arcPath (rooted at "data", e.g. "data/backups/a.tar")
// matches Home Assistant's backup exclusion patterns.
func IsExcluded(arcPath string, includeDatabase bool) bool {
	arcPath = path.Clean(arcPath)
	if arcPath == "data" || arcPath == "." {
		return false
	}
	rel := strings.TrimPrefix(arcPath, "data/")
	if rel == arcPath {
		return false
	}
	for _, pat := range ExcludeFromBackup {
		if matchFullGlob(pat, rel) {
			return true
		}
	}
	if !includeDatabase {
		for _, pat := range ExcludeDatabaseFromBackup {
			if matchFullGlob(pat, rel) {
				return true
			}
		}
	}
	return false
}

// matchFullGlob matches Python PurePath.full_match semantics for patterns used
// in EXCLUDE_FROM_BACKUP and EXCLUDE_DATABASE_FROM_BACKUP: "**" matches zero or
// more directory segments, and "*" matches within a single segment.
func matchFullGlob(pattern, rel string) bool {
	patSegs := strings.Split(pattern, "/")
	relSegs := strings.Split(rel, "/")
	return matchSegs(patSegs, relSegs)
}

func matchSegs(pat, rel []string) bool {
	for len(pat) > 0 {
		if pat[0] == "**" {
			pat = pat[1:]
			if len(pat) == 0 {
				return true
			}
			for i := 0; i <= len(rel); i++ {
				if matchSegs(pat, rel[i:]) {
					return true
				}
			}
			return false
		}
		if len(rel) == 0 {
			return false
		}
		ok, err := path.Match(pat[0], rel[0])
		if err != nil || !ok {
			return false
		}
		pat = pat[1:]
		rel = rel[1:]
	}
	return len(rel) == 0
}
