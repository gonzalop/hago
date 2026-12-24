package backup

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/recorder"
	"github.com/gonzalop/hago/internal/securetar"
	_ "modernc.org/sqlite"
)

func TestBackupIDAndSuggestedFilename(t *testing.T) {
	id := GenerateBackupID("2026-11-23T19:45:02.123456+00:00", "Daily Backup")
	// Matches hashlib.sha1(b"2026-11-23t19:45:02.123456+00:00 - daily backup").hexdigest()[:8]
	if len(id) != 8 {
		t.Fatalf("unexpected backup_id %q", id)
	}
	if id2 := GenerateBackupID("2026-11-23T19:45:02.123456+00:00", "DAILY BACKUP"); id2 != id {
		t.Fatalf("expected case-insensitive hash: %q vs %q", id, id2)
	}

	got, err := SuggestedFilenameFromNameDate("Daily  Backup", "2026-11-23T19:45:02.123456+00:00")
	if err != nil {
		t.Fatal(err)
	}
	want := "Daily_Backup_2026-11-23_19.45_02123456.tar"
	if got != want {
		t.Fatalf("SuggestedFilename = %q, want %q", got, want)
	}

	for _, bad := range []string{"", ".", "..", "foo/bar", `foo\bar`, "C:evil"} {
		if _, err := SuggestedFilenameFromNameDate(bad, "2026-11-23T19:45:02Z"); !errors.Is(err, ErrInvalidBackupFilename) {
			t.Errorf("name %q: expected ErrInvalidBackupFilename, got %v", bad, err)
		}
	}
}

func TestIsExcluded(t *testing.T) {
	excluded := []string{
		"data/backups/old.tar",
		"data/tmp_backups/stage.tar",
		"data/home-assistant.log",
		"data/home-assistant.log.1",
		"data/foo/__pycache__/bar.pyc",
		"data/.DS_Store",
		"data/sub/.DS_Store",
		"data/.HA_RESTORE",
		"data/home-assistant_v2.db-shm",
		"data/sub/home-assistant_v2.db-shm",
		"data/tts/clip.mp3",
		"data/.cache/font.ttf",
		"data/OZW_Log.txt",
	}
	for _, p := range excluded {
		if !IsExcluded(p, true) {
			t.Errorf("expected %q excluded", p)
		}
	}

	kept := []string{
		"data",
		"data/configuration.yaml",
		"data/.storage/auth",
		"data/backups/readme.txt",
		"data/home-assistant_v2.db",
		"data/home-assistant_v2.db-wal",
	}
	for _, p := range kept {
		if IsExcluded(p, true) {
			t.Errorf("expected %q kept when includeDatabase=true", p)
		}
	}

	if !IsExcluded("data/home-assistant_v2.db", false) {
		t.Error("expected db excluded when includeDatabase=false")
	}
	if !IsExcluded("data/sub/home-assistant_v2.db", false) {
		t.Error("expected subdir db excluded when includeDatabase=false")
	}
	if !IsExcluded("data/home-assistant_v2.db-wal", false) {
		t.Error("expected db-wal excluded when includeDatabase=false")
	}
	if !IsExcluded("data/sub/home-assistant_v2.db-wal", false) {
		t.Error("expected subdir db-wal excluded when includeDatabase=false")
	}
}

func TestCopyTarHeaderWithSizeDropsPAXSize(t *testing.T) {
	hdr := &tar.Header{
		Name: "homeassistant.tar.gz",
		Size: 9 << 30,
		PAXRecords: map[string]string{
			"size":  "9663676416",
			"mtime": "1700000000.0",
		},
	}
	out := copyTarHeaderWithSize(hdr, 1234)
	if out.Size != 1234 {
		t.Fatalf("Size = %d, want 1234", out.Size)
	}
	if _, ok := out.PAXRecords["size"]; ok {
		t.Fatalf("expected PAX size record to be dropped, got %v", out.PAXRecords)
	}
	if out.PAXRecords["mtime"] != "1700000000.0" {
		t.Fatalf("expected other PAX records preserved, got %v", out.PAXRecords)
	}
	if _, ok := hdr.PAXRecords["size"]; !ok {
		t.Fatal("original header PAXRecords was mutated")
	}
}

func TestStorageBackupPersistence(t *testing.T) {
	dir := t.TempDir()
	h := core.New(core.Options{ConfigDir: dir})
	defer h.Stop(context.Background())

	m := NewManager(ManagerOptions{Hass: h})
	autoName := "Nightly"
	copies := 5
	tStr := "03:30:00"
	m.Config.Update(func(c *ConfigData) {
		c.AutomaticBackupsConfigured = true
		c.CreateBackup.AgentIDs = []string{LocalAgentID}
		c.CreateBackup.Name = &autoName
		c.Retention.Copies = &copies
		c.Schedule.Recurrence = RecurrenceCustomDays
		c.Schedule.Days = []Day{DayMonday, DayFriday}
		c.Schedule.Time = &tStr
		c.Agents[LocalAgentID] = AgentConfig{Protected: false}
	})
	m.Known.Add(KnownBackup{
		BackupID:       "deadbeef",
		FailedAddons:   []AddonInfo{},
		FailedAgentIDs: []string{"remote.s3"},
		FailedFolders:  []Folder{},
	})

	if err := m.Store.SaveNow(); err != nil {
		t.Fatal(err)
	}

	stPath := filepath.Join(dir, ".storage", "backup")
	fi, err := os.Stat(stPath)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf(".storage/backup mode = %o, want 0600", fi.Mode().Perm())
	}

	raw, err := os.ReadFile(stPath)
	if err != nil {
		t.Fatal(err)
	}
	var env struct {
		Version      int              `json:"version"`
		MinorVersion int              `json:"minor_version"`
		Key          string           `json:"key"`
		Data         StoredBackupData `json:"data"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		t.Fatal(err)
	}
	if env.Version != 1 || env.MinorVersion != 9 || env.Key != "backup" {
		t.Fatalf("unexpected envelope: %+v", env)
	}

	// Reload into a fresh Manager and verify state matches.
	h2 := core.New(core.Options{ConfigDir: dir})
	defer h2.Stop(context.Background())
	m2 := NewManager(ManagerOptions{Hass: h2})
	if err := m2.Load(); err != nil {
		t.Fatal(err)
	}
	cfg := m2.Config.Data()
	if !cfg.AutomaticBackupsConfigured || cfg.Schedule.Recurrence != RecurrenceCustomDays || len(cfg.Schedule.Days) != 2 {
		t.Fatalf("reloaded config mismatch: %+v", cfg)
	}
	if cfg.Agents[LocalAgentID].Protected {
		t.Fatalf("expected %s protected=false", LocalAgentID)
	}
	if kb, ok := m2.Known.Get("deadbeef"); !ok || len(kb.FailedAgentIDs) != 1 || kb.FailedAgentIDs[0] != "remote.s3" {
		t.Fatalf("reloaded known backup mismatch: ok=%v kb=%+v", ok, kb)
	}
}

func TestCreateListDeleteAndAtomicRestoreWithRecorder(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, ".storage"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "configuration.yaml"), []byte("homeassistant:\n  name: Before\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "home-assistant.log"), []byte("skip log\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("configuration.yaml", filepath.Join(dir, "config_link.yaml")); err != nil {
		t.Fatal(err)
	}

	h := core.New(core.Options{ConfigDir: dir})
	defer h.Stop(context.Background())

	rec := recorder.New(recorder.Options{
		ConfigDir:      dir,
		CommitInterval: 1,
		Bus:            h.Bus,
	})
	rec.Start()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if !rec.WaitReady(ctx) {
		t.Fatal("recorder failed to become ready")
	}
	_ = h.Bus.Fire(core.EventHomeAssistantStarted, nil, core.OriginLocal, nil)
	_ = h.Bus.Fire(core.EventStateChanged, pyval.DictOf(
		"entity_id", "sensor.temp",
		"new_state", &core.State{EntityID: "sensor.temp", State: "21.5"},
	), core.OriginLocal, nil)
	if !rec.Flush(ctx) {
		t.Fatal("recorder flush failed")
	}

	nowFixed := time.Date(2026, 11, 23, 20, 15, 30, 123456000, time.UTC)
	m := NewManager(ManagerOptions{
		Hass:      h,
		ConfigDir: dir,
		HAVersion: "2026.10.2",
		Recorder:  rec,
		Now:       func() time.Time { return nowFixed },
	})
	if err := m.Load(); err != nil {
		t.Fatal(err)
	}

	var stages []ManagerState
	cancelSub := m.SubscribeEvents(func(ev ManagerEvent) {
		stages = append(stages, ev.ManagerState)
	})
	defer cancelSub()

	const pw = "AAAA-BBBB-CCCC-DDDD"
	mb, err := m.CreateBackup(ctx, CreateBackupParams{
		AgentIDs:             []string{LocalAgentID},
		IncludeDatabase:      true,
		IncludeHomeAssistant: true,
		Name:                 "PreUpgrade",
		Password:             pw,
	})
	if err != nil {
		t.Fatalf("CreateBackup: %v", err)
	}
	if mb.BackupID == "" || !mb.DatabaseIncluded || !mb.HomeAssistantIncluded {
		t.Fatalf("unexpected ManagerBackup: %+v", mb)
	}
	if st, ok := mb.Agents[LocalAgentID]; !ok || !st.Protected || st.Size <= 0 {
		t.Fatalf("unexpected agent status: %+v", mb.Agents)
	}
	if m.State() != StateIdle || len(stages) < 2 {
		t.Fatalf("unexpected state/events: state=%s stages=%v", m.State(), stages)
	}

	// Stop recorder cleanly before mutating/restoring config dir.
	rec.Stop(ctx)

	// Re-instantiate manager from disk only and list backups.
	mDisk := NewManager(ManagerOptions{ConfigDir: dir, HAVersion: "2026.10.2"})
	list, agentErrs := mDisk.ListBackups(ctx)
	if len(agentErrs) != 0 || list[mb.BackupID] == nil {
		t.Fatalf("ListBackups failed: list=%+v errs=%v", list, agentErrs)
	}

	localAg := mDisk.Agents()[LocalAgentID].(LocalAgent)
	tarPath, err := localAg.BackupPath(mb.BackupID)
	if err != nil {
		t.Fatal(err)
	}

	// Pre-restore validation negative cases BEFORE modifying config dir:
	if _, err := ValidateBackupForRestore(tarPath, "WRONG-PASSWORD", "2026.10.2", true, true); !errors.Is(err, ErrIncorrectPassword) {
		t.Fatalf("wrong password: got %v, want ErrIncorrectPassword", err)
	}
	if _, err := ValidateBackupForRestore(tarPath, pw, "2026.9.0", true, true); !errors.Is(err, ErrBackupReaderWriter) {
		t.Fatalf("newer HA version: got %v, want ErrBackupReaderWriter", err)
	}

	// Verify corrupt inner ciphertext is rejected by pre-restore validation.
	corruptPath := filepath.Join(t.TempDir(), "corrupt.tar")
	corruptArchiveMember(t, tarPath, corruptPath)
	if _, err := ValidateBackupForRestore(corruptPath, pw, "2026.10.2", true, true); err == nil {
		t.Fatal("expected pre-restore validation to reject corrupted archive")
	}

	// Mutate live config dir to verify atomic restore reverts everything cleanly.
	if err := os.WriteFile(filepath.Join(dir, "configuration.yaml"), []byte("corrupted-after-backup"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "extra_unwanted.txt"), []byte("remove me"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(dir, DefaultDBFile)); err != nil {
		t.Fatal(err)
	}

	// 1) Wrong password restore must leave mutated files untouched.
	if err := mDisk.RestoreBackup(ctx, mb.BackupID, LocalAgentID, "bad", true, true, true); !errors.Is(err, ErrIncorrectPassword) {
		t.Fatalf("restore with bad password: got %v", err)
	}
	if got, _ := os.ReadFile(filepath.Join(dir, "configuration.yaml")); string(got) != "corrupted-after-backup" {
		t.Fatal("config dir mutated after failed validation")
	}

	// 2) Valid password restore succeeds via staged .HA_RESTORE + ApplyPendingRestore.
	if err := mDisk.RestoreBackup(ctx, mb.BackupID, LocalAgentID, pw, true, true, false); err != nil {
		t.Fatalf("stage restore: %v", err)
	}
	applied, err := ApplyPendingRestore(dir, "2026.10.2")
	if err != nil || !applied {
		t.Fatalf("ApplyPendingRestore: applied=%v err=%v", applied, err)
	}
	res, err := ReadRestoreResult(dir)
	if err != nil || res == nil || !res.Success {
		t.Fatalf("ReadRestoreResult = %+v err=%v", res, err)
	}

	// Verify config files, exclusions, backups preservation, symlink, and SQLite DB!
	gotCfg, err := os.ReadFile(filepath.Join(dir, "configuration.yaml"))
	if err != nil || string(gotCfg) != "homeassistant:\n  name: Before\n" {
		t.Fatalf("restored configuration.yaml = %q err=%v", gotCfg, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "extra_unwanted.txt")); !os.IsNotExist(err) {
		t.Fatal("extra_unwanted.txt should have been cleared on restore")
	}
	if _, err := os.Stat(filepath.Join(dir, "home-assistant.log")); !os.IsNotExist(err) {
		t.Fatal("excluded home-assistant.log should not be in backup/restore")
	}
	if target, err := os.Readlink(filepath.Join(dir, "config_link.yaml")); err != nil || target != "configuration.yaml" {
		t.Fatalf("restored symlink = %q err=%v", target, err)
	}
	if _, err := os.Stat(tarPath); err != nil {
		t.Fatalf("local backup tar should be preserved after restore: %v", err)
	}
	db, err := sql.Open("sqlite", filepath.Join(dir, DefaultDBFile))
	if err != nil {
		t.Fatal(err)
	}
	var cnt int
	if err := db.QueryRow("SELECT COUNT(*) FROM states_meta WHERE entity_id = 'sensor.temp'").Scan(&cnt); err != nil || cnt != 1 {
		_ = db.Close()
		t.Fatalf("restored db count=%d err=%v", cnt, err)
	}
	_ = db.Close()

	// 3) Selective restore: RestoreHomeAssistant=true, RestoreDatabase=false keeps DB changes.
	if err := os.WriteFile(filepath.Join(dir, DefaultDBFile), []byte("live-db-marker"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := mDisk.RestoreBackup(ctx, mb.BackupID, LocalAgentID, pw, true, false, true); err != nil {
		t.Fatalf("restore without DB: %v", err)
	}
	if gotDB, _ := os.ReadFile(filepath.Join(dir, DefaultDBFile)); string(gotDB) != "live-db-marker" {
		t.Fatalf("DB should have been preserved when restoreDatabase=false, got %q", gotDB)
	}

	// 4) Selective restore: RestoreHomeAssistant=false, RestoreDatabase=true restores DB only.
	if err := os.WriteFile(filepath.Join(dir, "configuration.yaml"), []byte("keep-new-yaml"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := mDisk.RestoreBackup(ctx, mb.BackupID, LocalAgentID, pw, false, true, true); err != nil {
		t.Fatalf("restore DB only: %v", err)
	}
	if gotCfg2, _ := os.ReadFile(filepath.Join(dir, "configuration.yaml")); string(gotCfg2) != "keep-new-yaml" {
		t.Fatalf("configuration.yaml should be kept when restoreHA=false, got %q", gotCfg2)
	}
	db2, err := sql.Open("sqlite", filepath.Join(dir, DefaultDBFile))
	if err != nil {
		t.Fatal(err)
	}
	if err := db2.QueryRow("SELECT COUNT(*) FROM states_meta WHERE entity_id = 'sensor.temp'").Scan(&cnt); err != nil || cnt != 1 {
		_ = db2.Close()
		t.Fatalf("DB-only restore count=%d err=%v", cnt, err)
	}
	_ = db2.Close()

	// Python HA interop check: verify HA's backup.util.validate_password & backup.json parse it.
	py := filepath.Join("..", "..", "..", "scratch", "venv", "bin", "python")
	if _, err := os.Stat(py); err == nil {
		pyCheck := `
import json, sys, tarfile
from pathlib import Path
from securetar import SecureTarArchive, SecureTarFile

p = Path(sys.argv[1])
pwd = sys.argv[2]
with tarfile.open(p, "r:") as tf:
    meta = json.loads(tf.extractfile("./backup.json").read())
    assert meta["protected"] is True
    assert meta["homeassistant"]["exclude_database"] is False
    assert meta["homeassistant"]["version"] == "2026.10.2"
with SecureTarArchive(p, "r", password=pwd) as st:
    assert st.validate_password(st.tar.getmember("homeassistant.tar.gz"))
    raw = st.tar.extractfile("homeassistant.tar.gz")
    with SecureTarFile(p, gzip=True, password=pwd, fileobj=raw) as inner:
        names = [m.name for m in inner]
        assert "data/configuration.yaml" in names, names
        assert "data/home-assistant_v2.db" in names, names
`
		out, err := exec.Command(py, "-c", pyCheck, tarPath, pw).CombinedOutput()
		if err != nil {
			t.Fatalf("Python HA validation failed: %v\n%s", err, out)
		}
	}

	// DeleteBackup removes the .tar file and KnownBackup record.
	if err := mDisk.DeleteBackup(ctx, mb.BackupID, nil); err != nil {
		t.Fatalf("DeleteBackup: %v", err)
	}
	if _, err := os.Stat(tarPath); !os.IsNotExist(err) {
		t.Fatal("backup tar still exists after DeleteBackup")
	}
	if _, err := mDisk.GetBackup(ctx, mb.BackupID); !errors.Is(err, ErrBackupNotFound) {
		t.Fatalf("expected ErrBackupNotFound after delete, got %v", err)
	}
}

func TestValidatePathTraversalRejected(t *testing.T) {
	dir := t.TempDir()
	badTar := filepath.Join(dir, "traversal.tar")

	f, err := os.Create(badTar)
	if err != nil {
		t.Fatal(err)
	}
	aw, err := securetar.NewArchiveWriter(f, "", 3)
	if err != nil {
		t.Fatal(err)
	}
	_ = aw.AddBytes("./backup.json", []byte(`{"slug":"bad1","name":"bad","date":"2026-11-23T00:00:00Z","compressed":true,"protected":false,"homeassistant":{"version":"2026.10.2"}}`), time.Now())
	var gz bytes.Buffer
	gw := gzip.NewWriter(&gz)
	tw := tar.NewWriter(gw)
	_ = tw.WriteHeader(&tar.Header{Name: "../../etc/passwd", Mode: 0o644, Size: 4, Typeflag: tar.TypeReg})
	_, _ = tw.Write([]byte("pwn\n"))
	_ = tw.Close()
	_ = gw.Close()
	_ = aw.ImportTar("./homeassistant.tar.gz", bytes.NewReader(gz.Bytes()), uint64(gz.Len()))
	_ = aw.Close()
	_ = f.Close()

	if _, err := ValidateBackupForRestore(badTar, "", "2026.10.2", true, false); err == nil || !strings.Contains(err.Error(), "escapes") {
		t.Fatalf("expected path escape error, got %v", err)
	}
}

func corruptArchiveMember(t *testing.T, srcPath, dstPath string) {
	t.Helper()
	in, err := os.Open(srcPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = in.Close() }()
	out, err := os.Create(dstPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = out.Close() }()

	tr := tar.NewReader(in)
	tw := tar.NewWriter(out)
	for {
		h, err := tr.Next()
		if err != nil {
			break
		}
		var buf bytes.Buffer
		if _, err := buf.ReadFrom(tr); err != nil {
			t.Fatal(err)
		}
		data := buf.Bytes()
		if securetar.CleanMemberName(h.Name) == "homeassistant.tar.gz" && len(data) > 5 {
			data[len(data)-5] ^= 0xff
		}
		h.Size = int64(len(data))
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
}

// TestLoadAdjustsSupervisorSettings follows HA's test_config_load (the
// async_validate_config cases) and checks that known backups keep their
// stored order.
func TestLoadAdjustsSupervisorSettings(t *testing.T) {
	for _, tc := range []struct {
		name      string
		agents    []string
		allAddons bool
		addons    []string
		folders   []Folder
		want      []string
	}{
		{name: "hassio.local", agents: []string{"hassio.local", "test.remote"}, allAddons: true, want: []string{LocalAgentID, "test.remote"}},
		{name: "local kept", agents: []string{"test.remote", LocalAgentID, "hassio.local"}, addons: []string{"a"}, want: []string{"test.remote", LocalAgentID}},
		{name: "other hassio", agents: []string{"hassio.share"}, folders: []Folder{"media"}, want: []string{}},
		{name: "unchanged", agents: []string{"test.remote"}, want: []string{"test.remote"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			h := core.New(core.Options{ConfigDir: dir})
			defer h.Stop(context.Background())
			m := NewManager(ManagerOptions{Hass: h})
			m.Config.Update(func(c *ConfigData) {
				c.CreateBackup.AgentIDs = tc.agents
				c.CreateBackup.IncludeAllAddons = tc.allAddons
				c.CreateBackup.IncludeAddons = tc.addons
				c.CreateBackup.IncludeFolders = tc.folders
				c.CreateBackup.IncludeDatabase = true
			})
			for _, id := range []string{"f8ffdba9", "23f0cd02", "486c1d5a"} {
				m.Known.Add(KnownBackup{BackupID: id})
			}
			m.Known.Add(KnownBackup{BackupID: "23f0cd02", FailedAgentIDs: []string{"x"}})
			if err := m.Store.SaveNow(); err != nil {
				t.Fatal(err)
			}

			h2 := core.New(core.Options{ConfigDir: dir})
			defer h2.Stop(context.Background())
			m2 := NewManager(ManagerOptions{Hass: h2})
			if err := m2.Load(); err != nil {
				t.Fatal(err)
			}
			defer m2.Stop()
			cb := m2.Config.Data().CreateBackup
			if !slices.Equal(cb.AgentIDs, tc.want) || cb.IncludeAllAddons || cb.IncludeAddons != nil || cb.IncludeFolders != nil || !cb.IncludeDatabase {
				t.Errorf("create_backup = %+v, want agents %v", cb, tc.want)
			}
			var ids []string
			for _, kb := range m2.Known.List() {
				ids = append(ids, kb.BackupID)
			}
			if want := []string{"f8ffdba9", "23f0cd02", "486c1d5a"}; !slices.Equal(ids, want) {
				t.Errorf("known backups order %v, want %v", ids, want)
			}
		})
	}
}

func TestBackupAppsLocalFolderAlias(t *testing.T) {
	raw := []byte(`{
		"slug": "abcd1234",
		"name": "Supervisor Backup",
		"date": "2026-12-10T00:00:00+00:00",
		"folders": ["homeassistant", "apps/local", "share"],
		"compressed": true,
		"protected": false,
		"type": "partial",
		"version": 2
	}`)
	var meta ArchiveMeta
	if err := json.Unmarshal(raw, &meta); err != nil {
		t.Fatalf("json.Unmarshal: %v", err)
	}
	b, err := backupFromJSON(&meta, 1024)
	if err != nil {
		t.Fatalf("backupFromJSON: %v", err)
	}
	want := []Folder{FolderAddons, FolderShare}
	if !slices.Equal(b.Folders, want) {
		t.Fatalf("Folders = %v, want %v", b.Folders, want)
	}
}
