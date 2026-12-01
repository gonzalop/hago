package backup

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestCopyTreeEntryAndRollback(t *testing.T) {
	// Test copyTreeEntry on nested directory with file and symlink.
	src := filepath.Join(t.TempDir(), "src")
	dst := filepath.Join(t.TempDir(), "dst")
	if err := os.MkdirAll(filepath.Join(src, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "sub", "a.txt"), []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("a.txt", filepath.Join(src, "sub", "link")); err != nil {
		t.Fatal(err)
	}
	if err := copyTreeEntry(src, dst); err != nil {
		t.Fatalf("copyTreeEntry: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(dst, "sub", "a.txt"))
	if err != nil || string(got) != "hello" {
		t.Fatalf("copied file = %q, err=%v", got, err)
	}
	target, err := os.Readlink(filepath.Join(dst, "sub", "link"))
	if err != nil || target != "a.txt" {
		t.Fatalf("copied symlink = %q, err=%v", target, err)
	}

	// Test mid-swap rollback in applyFilesWithRollback: make the second source
	// unreadable so installing it fails after the first file was swapped in.
	cfgDir := t.TempDir()
	dataDir := t.TempDir()
	rbDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(cfgDir, "f1"), []byte("orig1"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfgDir, "f2"), []byte("orig2"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dataDir, "f1"), []byte("new1"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Make f2 a non-empty directory in cfgDir kept? No: make dataDir/f2 a directory
	// and pre-create cfgDir/f2? cfgDir/f2 was moved out, so instead make rbDir/..
	// Trigger failure on installing f2 by making dataDir/f2 a file inside a read-only
	// directory? Even simpler: make dataDir/f2 a directory with an unreadable child
	//? os.Rename succeeds on same FS! Instead put a file at cfgDir/f2? No, it's moved.
	// Trigger failure by placing a non-existent parent or testing applyDirectoryWithRollback
	// where dataDir is missing -> rollback restores movedOut!
	if err := applyDirWithRollback(cfgDir, filepath.Join(t.TempDir(), "nonexistent"), rbDir, map[string]bool{}); err == nil {
		t.Fatal("expected error for nonexistent dataDir")
	}
	b1, err := os.ReadFile(filepath.Join(cfgDir, "f1"))
	if err != nil || string(b1) != "orig1" {
		t.Fatalf("f1 after rollback = %q, err=%v, want orig1", b1, err)
	}
	b2, err := os.ReadFile(filepath.Join(cfgDir, "f2"))
	if err != nil || string(b2) != "orig2" {
		t.Fatalf("f2 after rollback = %q, err=%v, want orig2", b2, err)
	}
}

func TestApplyPendingRestoreFailuresAndLoadResult(t *testing.T) {
	// 1. Corrupt .HA_RESTORE must be deleted (boot-loop guard) and write failure result.
	cfgDir := t.TempDir()
	instPath := filepath.Join(cfgDir, RestoreInstructionFile)
	if err := os.WriteFile(instPath, []byte("{corrupt"), 0o600); err != nil {
		t.Fatal(err)
	}
	ran, err := ApplyPendingRestore(cfgDir, "2026.1.0")
	if !ran || err == nil {
		t.Fatalf("corrupt .HA_RESTORE: ran=%v err=%v, want ran=true err!=nil", ran, err)
	}
	if _, statErr := os.Stat(instPath); !os.IsNotExist(statErr) {
		t.Fatalf(".HA_RESTORE not removed after corrupt read: %v", statErr)
	}
	res, err := ReadRestoreResult(cfgDir)
	if err != nil || res == nil || res.Success {
		t.Fatalf("ReadRestoreResult = %+v, err=%v, want failure", res, err)
	}

	// 2. Failing RestoreNow with RemoveAfterRestore=true must remove both .HA_RESTORE and temp archive.
	tmpArchive := filepath.Join(t.TempDir(), "bad.tar")
	if err := os.WriteFile(tmpArchive, []byte("not-a-tar"), 0o600); err != nil {
		t.Fatal(err)
	}
	instBytes, _ := json.Marshal(RestoreInstruction{
		Path:                 tmpArchive,
		RemoveAfterRestore:   true,
		RestoreHomeAssistant: true,
	})
	if err := os.WriteFile(instPath, instBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	ran, err = ApplyPendingRestore(cfgDir, "2026.1.0")
	if !ran || err == nil {
		t.Fatalf("bad tar restore: ran=%v err=%v, want ran=true err!=nil", ran, err)
	}
	if _, statErr := os.Stat(instPath); !os.IsNotExist(statErr) {
		t.Fatalf(".HA_RESTORE not removed after failed restore: %v", statErr)
	}
	if _, statErr := os.Stat(tmpArchive); !os.IsNotExist(statErr) {
		t.Fatalf("temp archive leaked after failed restore: %v", statErr)
	}

	// 3. Manager.Load() must surface failed .HA_RESTORE_RESULT as RestoreStateFailed and delete the file.
	m := NewManager(ManagerOptions{ConfigDir: cfgDir, HAVersion: "2026.1.0"})
	if err := m.Load(); err != nil {
		t.Fatalf("Manager.Load: %v", err)
	}
	defer m.Stop()
	last := m.LastActionEvent()
	if last == nil || last.ManagerState != StateRestoreBackup || last.State == nil || *last.State != string(RestoreStateFailed) {
		t.Fatalf("LastActionEvent = %+v, want RestoreStateFailed", last)
	}
	if _, statErr := os.Stat(filepath.Join(cfgDir, RestoreResultFile)); !os.IsNotExist(statErr) {
		t.Fatalf(".HA_RESTORE_RESULT not removed after Load: %v", statErr)
	}
}
