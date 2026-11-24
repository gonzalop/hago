package backup

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/securetar"
)

func TestScheduleNextCalculationCatchupAndExecution(t *testing.T) {
	dir := t.TempDir()
	baseNow := time.Date(2026, 3, 2, 10, 0, 0, 0, time.UTC) // Monday
	clk := core.NewManualClock(baseNow)
	h := core.New(core.Options{ConfigDir: dir, Clock: clk, Timers: clk})

	m := NewManager(ManagerOptions{
		Hass:                  h,
		ConfigDir:             dir,
		HAVersion:             "2026.10.0",
		InstanceID:            "inst-1",
		Now:                   clk.Now,
		DisableScheduleJitter: true,
	})
	if err := m.Load(); err != nil {
		t.Fatal(err)
	}
	defer m.Stop()

	// Seed a missed completed automatic backup from 7 days ago with weekly schedule
	// (Wednesday) so the scheduler sets next_automatic_backup_additional = true.
	if err := os.WriteFile(filepath.Join(dir, "configuration.yaml"), []byte("homeassistant:\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	lastCompleted := baseNow.Add(-7 * 24 * time.Hour).Format(time.RFC3339)
	tStr := "04:45:00"
	m.UpdateConfig(func(d *ConfigData) {
		d.AutomaticBackupsConfigured = true
		d.LastCompletedAutomaticBackup = &lastCompleted
		d.CreateBackup.AgentIDs = []string{LocalAgentID}
		d.Schedule = ScheduleConfig{
			Recurrence: RecurrenceCustomDays,
			Days:       []Day{DayWednesday},
			Time:       &tStr,
		}
	})

	nextStr, additional := m.NextAutomaticBackup()
	if nextStr == nil {
		t.Fatal("expected next_automatic_backup to be scheduled")
	}
	if !additional {
		t.Fatalf("expected next_automatic_backup_additional=true for missed weekly run, got false (next=%s)", *nextStr)
	}
	nextT, err := time.Parse(time.RFC3339, *nextStr)
	if err != nil {
		t.Fatal(err)
	}
	wantCatchup := time.Date(2026, 3, 3, 4, 45, 0, 0, time.UTC) // Tuesday 04:45 catchup before Wednesday
	if !nextT.Equal(wantCatchup) {
		t.Fatalf("catchup = %s, want %s", nextT, wantCatchup)
	}

	// Advance clock to catchup time -> fires CreateAutomaticBackup in background.
	clk.Jump(wantCatchup.Add(time.Second).Sub(clk.Now()))
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		backups, _ := m.ListBackups(context.Background())
		if len(backups) == 1 && m.State() == StateIdle {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	backups, _ := m.ListBackups(context.Background())
	if len(backups) != 1 {
		t.Fatalf("backups after scheduled run = %d, want 1", len(backups))
	}
	nextAfter, addAfter := m.NextAutomaticBackup()
	if nextAfter == nil || addAfter {
		t.Fatalf("expected non-additional next scheduled backup after catchup, got %v additional=%v", nextAfter, addAfter)
	}
}

func TestRetentionCopiesAndDaysPreservingLastAndManual(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 4, 20, 12, 0, 0, 0, time.UTC)
	clk := core.NewManualClock(now.Add(-20 * 24 * time.Hour))
	m := NewManager(ManagerOptions{
		ConfigDir:  dir,
		HAVersion:  "2026.10.0",
		InstanceID: "inst-1",
		Now:        clk.Now,
	})
	if err := m.Load(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "configuration.yaml"), []byte("homeassistant:\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// 1 manual backup (never deleted by retention) and 4 automatic backups across dates.
	if _, err := m.CreateBackup(context.Background(), CreateBackupParams{
		Name:                  "manual-keep",
		IncludeHomeAssistant:  true,
		WithAutomaticSettings: false,
	}); err != nil {
		t.Fatal(err)
	}
	for i := range 4 {
		target := now.Add(-time.Duration(15-i*4) * 24 * time.Hour)
		if delta := target.Sub(clk.Now()); delta > 0 {
			clk.Jump(delta)
		}
		if _, err := m.CreateBackup(context.Background(), CreateBackupParams{
			Name:                  "auto-" + string(rune('a'+i)),
			IncludeHomeAssistant:  true,
			WithAutomaticSettings: true,
		}); err != nil {
			t.Fatal(err)
		}
	}
	if delta := now.Sub(clk.Now()); delta > 0 {
		clk.Jump(delta)
	}

	// Per-agent override retention.copies=nil prevents count pruning on backup.local.
	two := 2
	m.UpdateConfig(func(d *ConfigData) {
		d.Retention = RetentionConfig{Copies: &two}
		d.Agents[LocalAgentID] = AgentConfig{Protected: false, Retention: &RetentionConfig{Copies: nil}}
	})
	if err := m.DeleteBackupsExceedingConfiguredCount(context.Background()); err != nil {
		t.Fatal(err)
	}
	all, _ := m.ListBackups(context.Background())
	if len(all) != 5 {
		t.Fatalf("expected agent copies=nil override to keep all 5 backups, got %d", len(all))
	}

	// Remove per-agent override so global copies=2 applies -> keeps manual + 2 newest auto = 3.
	m.UpdateConfig(func(d *ConfigData) {
		delete(d.Agents, LocalAgentID)
	})
	if err := m.DeleteBackupsExceedingConfiguredCount(context.Background()); err != nil {
		t.Fatal(err)
	}
	all, _ = m.ListBackups(context.Background())
	if len(all) != 3 {
		t.Fatalf("after copies=2 expected 3 backups (1 manual + 2 auto), got %d", len(all))
	}

	// Apply days=1 retention where both remaining auto backups are older than 1 day:
	// the newest automatic backup MUST still be preserved along with the manual backup.
	oneDay := 1
	m.UpdateConfig(func(d *ConfigData) {
		d.Retention = RetentionConfig{Days: &oneDay}
	})
	if err := m.DeleteBackupsExceedingConfiguredDays(context.Background()); err != nil {
		t.Fatal(err)
	}
	all, _ = m.ListBackups(context.Background())
	if len(all) != 2 {
		t.Fatalf("after days=1 expected 2 backups (1 manual + 1 newest auto kept), got %d", len(all))
	}
}

func TestValidatePasswordStreamAndDecryptBackupVersions(t *testing.T) {
	dir := t.TempDir()
	cfgDir := filepath.Join(dir, "cfg")
	if err := os.MkdirAll(cfgDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfgDir, "configuration.yaml"), []byte("homeassistant:\n  name: DecryptTest\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	for _, ver := range []int{2, 3} {
		subDir := filepath.Join(dir, "m-"+string(rune('0'+ver)))
		m := NewManager(ManagerOptions{
			ConfigDir:        cfgDir,
			HAVersion:        "2026.10.0",
			SecureTarVersion: ver,
		})
		_ = subDir
		mb, err := m.CreateBackup(context.Background(), CreateBackupParams{
			Name:                 "enc",
			Password:             "secret-pass",
			IncludeHomeAssistant: true,
		})
		if err != nil {
			t.Fatal(err)
		}

		// Right password passes ValidatePasswordStream & CanDecryptOnDownload.
		if err := m.CanDecryptOnDownload(context.Background(), mb.BackupID, LocalAgentID, "secret-pass"); err != nil {
			t.Fatalf("v%d CanDecryptOnDownload good pw failed: %v", ver, err)
		}
		// Wrong password returns ErrIncorrectPassword.
		if err := m.CanDecryptOnDownload(context.Background(), mb.BackupID, LocalAgentID, "bad-pass"); !errors.Is(err, ErrIncorrectPassword) {
			t.Fatalf("v%d CanDecryptOnDownload bad pw = %v, want ErrIncorrectPassword", ver, err)
		}

		// DecryptBackup produces readable unencrypted backup tar with protected=false.
		_, _, _, p, err := m.OpenBackupDownload(context.Background(), mb.BackupID, LocalAgentID)
		if err != nil {
			t.Fatal(err)
		}
		f, err := os.Open(p)
		if err != nil {
			t.Fatal(err)
		}
		var out bytes.Buffer
		err = DecryptBackup(f, &out, "secret-pass")
		_ = f.Close()
		if err != nil {
			t.Fatalf("v%d DecryptBackup failed: %v", ver, err)
		}

		// Verify output tar has backup.json protected=false and plain homeassistant.tar.gz.
		tr := tar.NewReader(bytes.NewReader(out.Bytes()))
		sawMeta, sawHA := false, false
		for {
			hdr, err := tr.Next()
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				t.Fatal(err)
			}
			switch securetar.CleanMemberName(hdr.Name) {
			case "backup.json":
				var meta ArchiveMeta
				b, _ := io.ReadAll(tr)
				if err := json.Unmarshal(b, &meta); err != nil {
					t.Fatal(err)
				}
				if meta.Protected {
					t.Fatalf("v%d decrypted backup.json still protected=true", ver)
				}
				sawMeta = true
			case "homeassistant.tar.gz":
				if err := securetar.ValidateInnerTar(tr, hdr.Size, false, true, nil, false); err != nil {
					t.Fatalf("v%d decrypted inner tar invalid: %v", ver, err)
				}
				sawHA = true
			}
		}
		if !sawMeta || !sawHA {
			t.Fatalf("v%d missing members meta=%v ha=%v", ver, sawMeta, sawHA)
		}
		_ = m.DeleteBackup(context.Background(), mb.BackupID, nil)
	}
}
