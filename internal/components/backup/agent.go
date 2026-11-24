package backup

import (
	"context"
	"io"
)

// ProgressCallback reports bytes uploaded during Agent.UploadBackup.
type ProgressCallback func(bytesUploaded int64)

// Agent is the BackupAgent interface implemented by local and remote backup
// storage backends.
type Agent interface {
	Domain() string
	Name() string
	UniqueID() string
	AgentID() string

	ListBackups(ctx context.Context) ([]AgentBackup, error)
	GetBackup(ctx context.Context, backupID string) (AgentBackup, error)
	DownloadBackup(ctx context.Context, backupID string) (io.ReadCloser, error)
	UploadBackup(ctx context.Context, backup AgentBackup, openStream func(context.Context) (io.ReadCloser, error), onProgress ProgressCallback) error
	DeleteBackup(ctx context.Context, backupID string) error
}

// LocalAgent is implemented by agents storing backups on the local filesystem.
type LocalAgent interface {
	Agent
	BackupPath(backupID string) (string, error)
	NewBackupPath(backup AgentBackup) (string, error)
	RegisterExisting(backup AgentBackup, filePath string)
}
