package backup

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/storage"
)

func TestBackupStoreMigration(t *testing.T) {
	dir := t.TempDir()
	h := core.New(core.Options{ConfigDir: dir})
	p := filepath.Join(dir, storage.Dir, StorageKey)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	v11 := `{
		"version": 1, "minor_version": 1, "key": "backup",
		"data": {
			"backups": [{"backup_id": "b1", "failed_agent_ids": []}],
			"config": {
				"create_backup": {"agent_ids": [], "include_addons": null, "include_all_addons": false, "include_database": true, "include_folders": null, "name": null, "password": "secret"},
				"retention": {"copies": 0, "days": 0},
				"schedule": {"state": "mon"}
			}
		}
	}`
	if err := os.WriteFile(p, []byte(v11), 0o600); err != nil {
		t.Fatal(err)
	}
	st, cfg, known := NewStore(h)
	if err := st.Load(); err != nil {
		t.Fatalf("Load v1.1: %v", err)
	}
	data := cfg.Data()
	if !data.AutomaticBackupsConfigured {
		t.Error("expected automatic_backups_configured=true")
	}
	if data.Retention.Copies != nil || data.Retention.Days != nil {
		t.Errorf("retention copies/days should be nil, got %+v", data.Retention)
	}
	if data.Schedule.Recurrence != "custom_days" || len(data.Schedule.Days) != 1 || data.Schedule.Days[0] != "mon" {
		t.Errorf("schedule = %+v", data.Schedule)
	}
	if kb, ok := known.Get("b1"); !ok || kb.BackupID != "b1" {
		t.Errorf("known backup missing: %+v", kb)
	}
	// Verify rewritten at 1.9
	raw, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := storage.Decode(raw, StorageKey, StorageVersion, StorageMinorVersion); err != nil {
		t.Fatalf("rewritten store not at 1.9: %v", err)
	}
}
