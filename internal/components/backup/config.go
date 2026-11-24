package backup

import "sync"

// StorageVersion and StorageMinorVersion match homeassistant/components/backup/store.py.
const (
	StorageKey          = Domain
	StorageVersion      = 1
	StorageMinorVersion = 9
)

// ScheduleRecurrence represents HA's ScheduleRecurrence.
type ScheduleRecurrence string

// Schedule recurrence values.
const (
	RecurrenceNever      ScheduleRecurrence = "never"
	RecurrenceDaily      ScheduleRecurrence = "daily"
	RecurrenceCustomDays ScheduleRecurrence = "custom_days"
)

// Day represents a weekday in custom schedule recurrence.
type Day string

// Weekday values for custom schedule recurrence.
const (
	DayMonday    Day = "mon"
	DayTuesday   Day = "tue"
	DayWednesday Day = "wed"
	DayThursday  Day = "thu"
	DayFriday    Day = "fri"
	DaySaturday  Day = "sat"
	DaySunday    Day = "sun"
)

// RetentionConfig matches StoredRetentionConfig / BaseRetentionConfig.
type RetentionConfig struct {
	Copies *int `json:"copies"`
	Days   *int `json:"days"`
}

// AgentConfig matches StoredAgentConfig.
type AgentConfig struct {
	Protected bool             `json:"protected"`
	Retention *RetentionConfig `json:"retention"`
}

// CreateBackupConfig matches StoredCreateBackupConfig.
type CreateBackupConfig struct {
	AgentIDs         []string `json:"agent_ids"`
	IncludeAddons    []string `json:"include_addons"`
	IncludeAllAddons bool     `json:"include_all_addons"`
	IncludeDatabase  bool     `json:"include_database"`
	IncludeFolders   []Folder `json:"include_folders"`
	Name             *string  `json:"name"`
	Password         *string  `json:"password"`
}

// ScheduleConfig matches StoredBackupSchedule.
type ScheduleConfig struct {
	Days       []Day              `json:"days"`
	Recurrence ScheduleRecurrence `json:"recurrence"`
	Time       *string            `json:"time"`
}

// ConfigData matches StoredBackupConfig in .storage/backup.
type ConfigData struct {
	Agents                           map[string]AgentConfig `json:"agents"`
	AutomaticBackupsConfigured       bool                   `json:"automatic_backups_configured"`
	CreateBackup                     CreateBackupConfig     `json:"create_backup"`
	LastAttemptedAutomaticBackup     *string                `json:"last_attempted_automatic_backup"`
	LastCompletedAutomaticBackup     *string                `json:"last_completed_automatic_backup"`
	LastCompletedAutomaticBackupSize *int64                 `json:"last_completed_automatic_backup_size"`
	Retention                        RetentionConfig        `json:"retention"`
	Schedule                         ScheduleConfig         `json:"schedule"`
}

// KnownBackup matches StoredKnownBackup in .storage/backup.
type KnownBackup struct {
	BackupID       string      `json:"backup_id"`
	FailedAddons   []AddonInfo `json:"failed_addons"`
	FailedAgentIDs []string    `json:"failed_agent_ids"`
	FailedFolders  []Folder    `json:"failed_folders"`
}

// StoredBackupData matches StoredBackupData in .storage/backup.
type StoredBackupData struct {
	Backups []KnownBackup `json:"backups"`
	Config  ConfigData    `json:"config"`
}

// DefaultConfigData returns HA's initial backup config defaults.
func DefaultConfigData() ConfigData {
	return ConfigData{
		Agents: map[string]AgentConfig{},
		CreateBackup: CreateBackupConfig{
			AgentIDs:        []string{},
			IncludeDatabase: true,
		},
		Schedule: ScheduleConfig{
			Days:       []Day{},
			Recurrence: RecurrenceNever,
		},
	}
}

// ConfigManager holds the live ConfigData protected by a mutex.
type ConfigManager struct {
	mu   sync.RWMutex
	data ConfigData
	save func()
}

// NewConfigManager creates a ConfigManager initialized with defaults.
func NewConfigManager(save func()) *ConfigManager {
	return &ConfigManager{
		data: DefaultConfigData(),
		save: save,
	}
}

// Data returns a snapshot copy of the current ConfigData.
func (c *ConfigManager) Data() ConfigData {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return cloneConfigData(c.data)
}

// Load replaces config data from storage.
func (c *ConfigManager) Load(d ConfigData) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.data = normalizeConfigData(d)
}

// Update mutates the config via fn and schedules a store save.
func (c *ConfigManager) Update(fn func(*ConfigData)) {
	c.mu.Lock()
	fn(&c.data)
	c.data = normalizeConfigData(c.data)
	c.mu.Unlock()
	if c.save != nil {
		c.save()
	}
}

// AgentProtected reports whether backups uploaded/created for agentID should be
// encrypted (defaults to true unless configured with protected=false).
func (c *ConfigManager) AgentProtected(agentID string) bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	ac, ok := c.data.Agents[agentID]
	if !ok {
		return true
	}
	return ac.Protected
}

func normalizeConfigData(d ConfigData) ConfigData {
	if d.Agents == nil {
		d.Agents = map[string]AgentConfig{}
	}
	if d.CreateBackup.AgentIDs == nil {
		d.CreateBackup.AgentIDs = []string{}
	}
	if d.Schedule.Days == nil {
		d.Schedule.Days = []Day{}
	}
	if d.Schedule.Recurrence == "" {
		d.Schedule.Recurrence = RecurrenceNever
	}
	return d
}

func cloneConfigData(d ConfigData) ConfigData {
	out := d
	out.Agents = make(map[string]AgentConfig, len(d.Agents))
	for k, v := range d.Agents {
		ac := AgentConfig{Protected: v.Protected}
		if v.Retention != nil {
			r := RetentionConfig{
				Copies: cloneIntPtr(v.Retention.Copies),
				Days:   cloneIntPtr(v.Retention.Days),
			}
			ac.Retention = &r
		}
		out.Agents[k] = ac
	}
	out.CreateBackup.AgentIDs = append([]string{}, d.CreateBackup.AgentIDs...)
	if d.CreateBackup.IncludeAddons != nil {
		out.CreateBackup.IncludeAddons = append([]string{}, d.CreateBackup.IncludeAddons...)
	}
	if d.CreateBackup.IncludeFolders != nil {
		out.CreateBackup.IncludeFolders = append([]Folder{}, d.CreateBackup.IncludeFolders...)
	}
	out.CreateBackup.Name = cloneStrPtr(d.CreateBackup.Name)
	out.CreateBackup.Password = cloneStrPtr(d.CreateBackup.Password)
	out.LastAttemptedAutomaticBackup = cloneStrPtr(d.LastAttemptedAutomaticBackup)
	out.LastCompletedAutomaticBackup = cloneStrPtr(d.LastCompletedAutomaticBackup)
	out.LastCompletedAutomaticBackupSize = cloneInt64Ptr(d.LastCompletedAutomaticBackupSize)
	out.Retention = RetentionConfig{
		Copies: cloneIntPtr(d.Retention.Copies),
		Days:   cloneIntPtr(d.Retention.Days),
	}
	out.Schedule.Days = append([]Day{}, d.Schedule.Days...)
	out.Schedule.Time = cloneStrPtr(d.Schedule.Time)
	return out
}

func cloneStrPtr(p *string) *string {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func cloneIntPtr(p *int) *int {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func cloneInt64Ptr(p *int64) *int64 {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}
