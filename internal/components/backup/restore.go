package backup

import (
	"archive/tar"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/gonzalop/hago/internal/securetar"
)

// RestoreInstruction matches .HA_RESTORE written by CoreBackupReaderWriter.
type RestoreInstruction struct {
	Path                 string  `json:"path"`
	Password             *string `json:"password"`
	RemoveAfterRestore   bool    `json:"remove_after_restore"`
	RestoreDatabase      bool    `json:"restore_database"`
	RestoreHomeAssistant bool    `json:"restore_homeassistant"`
}

// RestoreResult matches .HA_RESTORE_RESULT read back after restart.
type RestoreResult struct {
	Success   bool    `json:"success"`
	Error     *string `json:"error"`
	ErrorType *string `json:"error_type"`
}

// ValidatedRestore contains pre-validated backup metadata prior to extracting
// or modifying ConfigDir.
type ValidatedRestore struct {
	Meta         *ArchiveMeta
	InnerMember  string
	HasDatabase  bool
	HasDataFiles bool
}

// CompareHAVersion compares dotted Home Assistant versions (e.g. "2026.10.2").
// Returns -1 if a < b, 0 if equal, +1 if a > b.
func CompareHAVersion(a, b string) int {
	pa := splitVersionParts(a)
	pb := splitVersionParts(b)
	n := max(len(pa), len(pb))
	for i := range n {
		var va, vb int
		if i < len(pa) {
			va = pa[i]
		}
		if i < len(pb) {
			vb = pb[i]
		}
		if va < vb {
			return -1
		}
		if va > vb {
			return 1
		}
	}
	return 0
}

func splitVersionParts(v string) []int {
	v = strings.TrimSpace(v)
	// Strip suffixes like "2026.10.0.dev0" or "2026.10.0b1" cleanly on numeric prefix.
	parts := strings.Split(v, ".")
	out := make([]int, 0, len(parts))
	for _, p := range parts {
		digits := p
		for i, ch := range p {
			if ch < '0' || ch > '9' {
				digits = p[:i]
				break
			}
		}
		if digits == "" {
			break
		}
		n, err := strconv.Atoi(digits)
		if err != nil {
			break
		}
		out = append(out, n)
	}
	return out
}

// ValidateBackupForRestore performs full pre-restore validation: checks outer
// tar, backup.json, Home Assistant version compatibility, password validity,
// end-to-end AEAD/stream integrity of homeassistant.tar[.gz], path traversal
// safety, and presence of expected restore contents.
func ValidateBackupForRestore(archivePath, password, currentHAVersion string, restoreHA, restoreDB bool) (*ValidatedRestore, error) {
	if !restoreHA && !restoreDB {
		return nil, fmt.Errorf("%w: Home Assistant or database must be included in restore", ErrBackupReaderWriter)
	}
	f, err := os.Open(archivePath)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()

	meta, innerName, err := findMetaAndInnerMember(f)
	if err != nil {
		return nil, err
	}
	if meta.HomeAssistant == nil || meta.HomeAssistant.Version == "" {
		return nil, fmt.Errorf("%w: backup does not include Home Assistant", ErrBackupReaderWriter)
	}
	if currentHAVersion != "" && CompareHAVersion(meta.HomeAssistant.Version, currentHAVersion) > 0 {
		return nil, fmt.Errorf("%w: you need at least Home Assistant version %s to restore this backup",
			ErrBackupReaderWriter, meta.HomeAssistant.Version)
	}

	// Re-open or rewind to read and validate the entire inner tar end-to-end.
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return nil, err
	}
	tr := tar.NewReader(f)
	var keyCtx *securetar.RootKeyContext
	if password != "" {
		keyCtx = securetar.NewRootKeyContext(password)
	} else if meta.Protected {
		return nil, ErrIncorrectPassword
	}

	for {
		hdr, err := tr.Next()
		if err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return nil, err
		}
		if securetar.CleanMemberName(hdr.Name) != innerName {
			continue
		}
		itr, closeFn, err := securetar.OpenInnerTar(tr, hdr.Size, meta.Protected, meta.Compressed, keyCtx)
		if err != nil {
			if errors.Is(err, securetar.ErrInvalidPassword) || errors.Is(err, securetar.ErrRead) {
				return nil, ErrIncorrectPassword
			}
			if errors.Is(err, securetar.ErrUnsupportedVersion) {
				return nil, ErrUnsupportedVersion
			}
			return nil, err
		}
		res := &ValidatedRestore{
			Meta:        meta,
			InnerMember: innerName,
		}
		entries := 0
		seenSymlinks := map[string]bool{}
		for {
			ih, err := itr.Next()
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				_ = closeFn()
				return nil, fmt.Errorf("%w: invalid inner tar entry: %w", ErrBackupReaderWriter, err)
			}
			entries++
			if securetar.MaxInnerTarEntries > 0 && entries > securetar.MaxInnerTarEntries {
				_ = closeFn()
				return nil, fmt.Errorf("%w: %w", ErrBackupReaderWriter, securetar.ErrArchiveTooLarge)
			}
			rel, err := cleanSafeRel(ih.Name)
			if err != nil {
				_ = closeFn()
				return nil, err
			}
			if err := rejectSeenSymlinkAncestors(seenSymlinks, rel, ih.Typeflag); err != nil {
				_ = closeFn()
				return nil, err
			}
			if ih.Typeflag == tar.TypeSymlink {
				if err := validateSymlinkTarget(ih.Name, ih.Linkname); err != nil {
					_ = closeFn()
					return nil, err
				}
				seenSymlinks[rel] = true
			}
			cleanInner := path.Clean(ih.Name)
			if strings.HasPrefix(cleanInner, "data/") && cleanInner != "data" {
				res.HasDataFiles = true
			}
			if cleanInner == "data/"+DefaultDBFile {
				res.HasDatabase = true
			}
			if _, err := io.Copy(io.Discard, itr); err != nil {
				_ = closeFn()
				return nil, fmt.Errorf("%w: corrupt archive entry %s: %w", ErrBackupReaderWriter, ih.Name, err)
			}
		}
		if err := closeFn(); err != nil {
			return nil, fmt.Errorf("%w: corrupt inner stream: %w", ErrBackupReaderWriter, err)
		}
		if restoreDB && !restoreHA && !res.HasDatabase {
			return nil, fmt.Errorf("%w: backup does not contain %s", ErrBackupReaderWriter, DefaultDBFile)
		}
		return res, nil
	}
	return nil, fmt.Errorf("%w: backup does not contain %s", ErrBackupReaderWriter, innerName)
}

func findMetaAndInnerMember(r io.Reader) (*ArchiveMeta, string, error) {
	tr := tar.NewReader(r)
	var meta *ArchiveMeta
	members := map[string]bool{}
	for {
		hdr, err := tr.Next()
		if err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return nil, "", err
		}
		clean := securetar.CleanMemberName(hdr.Name)
		members[clean] = true
		if clean == "backup.json" {
			raw, err := io.ReadAll(io.LimitReader(tr, 16<<20))
			if err != nil {
				return nil, "", err
			}
			var decoded ArchiveMeta
			if err := json.Unmarshal(raw, &decoded); err != nil {
				return nil, "", err
			}
			meta = &decoded
		}
	}
	if meta == nil {
		return nil, "", fmt.Errorf("%w: backup does not contain backup.json", ErrBackupReaderWriter)
	}
	innerName := "homeassistant.tar"
	if meta.Compressed {
		innerName = "homeassistant.tar.gz"
	}
	if !members[innerName] {
		return nil, "", fmt.Errorf("%w: backup does not contain %s", ErrBackupReaderWriter, innerName)
	}
	return meta, innerName, nil
}

// WriteRestoreInstruction pre-validates archivePath and writes .HA_RESTORE in
// configDir so restore executes cleanly on next restart.
func WriteRestoreInstruction(configDir, currentHAVersion string, inst RestoreInstruction) error {
	pw := ""
	if inst.Password != nil {
		pw = *inst.Password
	}
	if _, err := ValidateBackupForRestore(
		inst.Path, pw, currentHAVersion, inst.RestoreHomeAssistant, inst.RestoreDatabase,
	); err != nil {
		return err
	}
	b, err := json.Marshal(inst)
	if err != nil {
		return err
	}
	target := filepath.Join(configDir, RestoreInstructionFile)
	tmp, err := os.CreateTemp(configDir, ".HA_RESTORE-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	ok := false
	defer func() {
		_ = tmp.Close()
		if !ok {
			_ = os.Remove(tmpName)
		}
	}()
	if _, err := tmp.Write(b); err != nil {
		return err
	}
	if err := tmp.Sync(); err != nil {
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, target); err != nil {
		return err
	}
	ok = true
	return nil
}

// ApplyPendingRestore checks configDir for .HA_RESTORE (always removing it first
// to prevent boot loops), restores the backup if present, writes
// .HA_RESTORE_RESULT, and reports (restored, error).
func ApplyPendingRestore(configDir, currentHAVersion string) (bool, error) {
	instPath := filepath.Join(configDir, RestoreInstructionFile)
	raw, err := os.ReadFile(instPath)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	// Always remove instruction file before applying restore to prevent a boot loop.
	_ = os.Remove(instPath)
	if err != nil {
		writeRestoreResult(configDir, err)
		return true, err
	}
	var inst RestoreInstruction
	if err := json.Unmarshal(raw, &inst); err != nil {
		writeRestoreResult(configDir, err)
		return true, err
	}
	if inst.RemoveAfterRestore && inst.Path != "" {
		defer func() { _ = os.Remove(inst.Path) }()
	}
	if err := RestoreNow(configDir, currentHAVersion, inst); err != nil {
		writeRestoreResult(configDir, err)
		return true, err
	}
	writeRestoreResult(configDir, nil)
	return true, nil
}

// ReadRestoreResult loads and returns .HA_RESTORE_RESULT if present.
func ReadRestoreResult(configDir string) (*RestoreResult, error) {
	raw, err := os.ReadFile(filepath.Join(configDir, RestoreResultFile))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var res RestoreResult
	if err := json.Unmarshal(raw, &res); err != nil {
		return nil, err
	}
	return &res, nil
}

func writeRestoreResult(configDir string, restoreErr error) {
	res := RestoreResult{Success: restoreErr == nil}
	if restoreErr != nil {
		msg := restoreErr.Error()
		typ := fmt.Sprintf("%T", restoreErr)
		res.Error = &msg
		res.ErrorType = &typ
	}
	b, _ := json.Marshal(res)
	_ = os.WriteFile(filepath.Join(configDir, RestoreResultFile), b, 0o600)
}

// RestoreNow validates the backup archive, extracts it completely into a staging
// directory, and atomically applies the restore into configDir with rollback on
// failure. Backups in <configDir>/backups/ are always preserved, and SQLite
// database files are preserved when inst.RestoreDatabase is false.
func RestoreNow(configDir, currentHAVersion string, inst RestoreInstruction) error {
	pw := ""
	if inst.Password != nil {
		pw = *inst.Password
	}
	validated, err := ValidateBackupForRestore(
		inst.Path, pw, currentHAVersion, inst.RestoreHomeAssistant, inst.RestoreDatabase,
	)
	if err != nil {
		return err
	}

	stageDir, err := os.MkdirTemp("", "hago-restore-stage-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(stageDir) }()

	extractRoot := filepath.Join(stageDir, "homeassistant")
	if err := extractInnerArchiveToDir(inst.Path, validated.InnerMember, validated.Meta, pw, extractRoot); err != nil {
		return err
	}

	dataDir := filepath.Join(extractRoot, "data")
	if _, err := os.Stat(dataDir); err != nil {
		return fmt.Errorf("%w: extracted backup missing data directory: %w", ErrBackupReaderWriter, err)
	}

	rollbackDir, err := os.MkdirTemp("", "hago-restore-rollback-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(rollbackDir) }()

	if inst.RestoreHomeAssistant {
		keep := map[string]bool{
			BackupDirName:     true,
			RestoreResultFile: true,
		}
		if !inst.RestoreDatabase {
			keep[DefaultDBFile] = true
			keep[DefaultDBFile+"-wal"] = true
			keep[DefaultDBFile+"-shm"] = true
		}
		return applyDirWithRollback(configDir, dataDir, rollbackDir, keep)
	}

	// RestoreDatabase only.
	dbNames := []string{DefaultDBFile, DefaultDBFile + "-wal", DefaultDBFile + "-shm"}
	return applyFilesWithRollback(configDir, dataDir, rollbackDir, dbNames)
}

func extractInnerArchiveToDir(archivePath, innerMember string, meta *ArchiveMeta, password, destDir string) error {
	f, err := os.Open(archivePath)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()

	if err := os.MkdirAll(destDir, 0o755); err != nil {
		return err
	}
	tr := tar.NewReader(f)
	var keyCtx *securetar.RootKeyContext
	if meta.Protected {
		keyCtx = securetar.NewRootKeyContext(password)
	}
	for {
		hdr, err := tr.Next()
		if err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return err
		}
		if securetar.CleanMemberName(hdr.Name) != innerMember {
			continue
		}
		itr, closeFn, err := securetar.OpenInnerTar(tr, hdr.Size, meta.Protected, meta.Compressed, keyCtx)
		if err != nil {
			return err
		}

		if err := os.MkdirAll(destDir, 0o755); err != nil {
			_ = closeFn()
			return err
		}
		root, err := os.OpenRoot(destDir)
		if err != nil {
			_ = closeFn()
			return err
		}
		closeAll := func() {
			_ = root.Close()
			_ = closeFn()
		}

		entries := 0
		for {
			ih, err := itr.Next()
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				closeAll()
				return err
			}
			entries++
			if securetar.MaxInnerTarEntries > 0 && entries > securetar.MaxInnerTarEntries {
				closeAll()
				return fmt.Errorf("%w: %w", ErrBackupReaderWriter, securetar.ErrArchiveTooLarge)
			}
			rel, err := cleanSafeRel(ih.Name)
			if err != nil {
				closeAll()
				return err
			}
			if err := rejectSymlinkAncestors(root, rel); err != nil {
				closeAll()
				return err
			}
			switch ih.Typeflag {
			case tar.TypeDir:
				if rel == "." {
					continue
				}
				if fi, err := root.Lstat(rel); err == nil && fi.Mode()&fs.ModeSymlink != 0 {
					closeAll()
					return fmt.Errorf("%w: directory entry collides with symlink: %s", ErrBackupReaderWriter, ih.Name)
				}
				if err := root.MkdirAll(rel, permOrDefault(ih.Mode, 0o755)); err != nil {
					closeAll()
					return err
				}
			case tar.TypeReg:
				if rel == "." {
					closeAll()
					return fmt.Errorf("%w: invalid regular file path: %s", ErrBackupReaderWriter, ih.Name)
				}
				if fi, err := root.Lstat(rel); err == nil && fi.Mode()&fs.ModeSymlink != 0 {
					closeAll()
					return fmt.Errorf("%w: regular file entry collides with symlink: %s", ErrBackupReaderWriter, ih.Name)
				}
				if dir := path.Dir(rel); dir != "." {
					if err := root.MkdirAll(dir, 0o755); err != nil {
						closeAll()
						return err
					}
				}
				out, err := root.OpenFile(rel, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, permOrDefault(ih.Mode, 0o644))
				if err != nil {
					closeAll()
					return err
				}
				_, copyErr := io.CopyN(out, itr, ih.Size)
				closeErr := out.Close()
				if copyErr != nil {
					closeAll()
					return copyErr
				}
				if closeErr != nil {
					closeAll()
					return closeErr
				}
			case tar.TypeSymlink:
				if err := validateSymlinkTarget(ih.Name, ih.Linkname); err != nil {
					closeAll()
					return err
				}
				if dir := path.Dir(rel); dir != "." {
					if err := root.MkdirAll(dir, 0o755); err != nil {
						closeAll()
						return err
					}
				}
				_ = root.Remove(rel)
				if err := root.Symlink(ih.Linkname, rel); err != nil {
					closeAll()
					return err
				}
			}
		}
		if err := root.Close(); err != nil {
			_ = closeFn()
			return err
		}
		return closeFn()
	}
	return fmt.Errorf("%w: missing %s", ErrBackupReaderWriter, innerMember)
}

func permOrDefault(mode int64, def fs.FileMode) fs.FileMode {
	p := fs.FileMode(mode) & fs.ModePerm
	if p == 0 {
		return def
	}
	return p
}

// rejectSeenSymlinkAncestors checks a tar entry path against previously seen
// symlink members during pre-validation (before extraction).
func rejectSeenSymlinkAncestors(seen map[string]bool, rel string, typeflag byte) error {
	if typeflag != tar.TypeSymlink && seen[rel] {
		return fmt.Errorf("%w: entry collides with symlink: %s", ErrBackupReaderWriter, rel)
	}
	dir := path.Dir(rel)
	if dir == "." || dir == "" {
		return nil
	}
	cur := ""
	for part := range strings.SplitSeq(dir, "/") {
		if cur == "" {
			cur = part
		} else {
			cur += "/" + part
		}
		if seen[cur] {
			return fmt.Errorf("%w: path traverses symlink ancestor %q: %s", ErrBackupReaderWriter, cur, rel)
		}
	}
	return nil
}

// rejectSymlinkAncestors verifies that no ancestor directory of rel inside root
// is a symlink, preventing symlink-chain traversal that bypasses lexical checks.
func rejectSymlinkAncestors(root *os.Root, rel string) error {
	dir := path.Dir(rel)
	if dir == "." || dir == "" {
		return nil
	}
	cur := ""
	for part := range strings.SplitSeq(dir, "/") {
		if cur == "" {
			cur = part
		} else {
			cur += "/" + part
		}
		fi, err := root.Lstat(cur)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		if fi.Mode()&fs.ModeSymlink != 0 {
			return fmt.Errorf("%w: path traverses symlink ancestor %q: %s", ErrBackupReaderWriter, cur, rel)
		}
	}
	return nil
}

// applyDirWithRollback swaps top-level entries of configDir with dataDir
// (preserving keys in keep), rolling back automatically on error.
func applyDirWithRollback(configDir, dataDir, rollbackDir string, keep map[string]bool) error {
	existing, err := os.ReadDir(configDir)
	if err != nil {
		return err
	}
	var movedOut []string
	var installed []string

	rollback := func() {
		for _, name := range installed {
			_ = os.RemoveAll(filepath.Join(configDir, name))
		}
		for _, name := range movedOut {
			_ = moveOrCopyEntry(filepath.Join(rollbackDir, name), filepath.Join(configDir, name))
		}
	}

	for _, entry := range existing {
		name := entry.Name()
		if keep[name] {
			continue
		}
		if err := moveOrCopyEntry(filepath.Join(configDir, name), filepath.Join(rollbackDir, name)); err != nil {
			rollback()
			return err
		}
		movedOut = append(movedOut, name)
	}

	srcEntries, err := os.ReadDir(dataDir)
	if err != nil {
		rollback()
		return err
	}
	for _, entry := range srcEntries {
		name := entry.Name()
		if keep[name] {
			continue
		}
		installed = append(installed, name)
		if err := moveOrCopyEntry(filepath.Join(dataDir, name), filepath.Join(configDir, name)); err != nil {
			rollback()
			return err
		}
	}
	return nil
}

func applyFilesWithRollback(configDir, dataDir, rollbackDir string, names []string) error {
	var movedOut []string
	var installed []string
	rollback := func() {
		for _, name := range installed {
			_ = os.RemoveAll(filepath.Join(configDir, name))
		}
		for _, name := range movedOut {
			_ = moveOrCopyEntry(filepath.Join(rollbackDir, name), filepath.Join(configDir, name))
		}
	}

	for _, name := range names {
		p := filepath.Join(configDir, name)
		if _, err := os.Lstat(p); err == nil {
			if err := moveOrCopyEntry(p, filepath.Join(rollbackDir, name)); err != nil {
				rollback()
				return err
			}
			movedOut = append(movedOut, name)
		}
	}
	for _, name := range names {
		src := filepath.Join(dataDir, name)
		if _, err := os.Lstat(src); errors.Is(err, os.ErrNotExist) {
			continue
		}
		installed = append(installed, name)
		if err := moveOrCopyEntry(src, filepath.Join(configDir, name)); err != nil {
			rollback()
			return err
		}
	}
	return nil
}

func moveOrCopyEntry(src, dst string) error {
	if err := os.Rename(src, dst); err == nil {
		return nil
	}
	// Cross-filesystem fallback: recursive copy + remove src.
	if err := copyTreeEntry(src, dst); err != nil {
		return err
	}
	return os.RemoveAll(src)
}

func copyTreeEntry(src, dst string) error {
	info, err := os.Lstat(src)
	if err != nil {
		return err
	}
	if info.Mode()&fs.ModeSymlink != 0 {
		target, err := os.Readlink(src)
		if err != nil {
			return err
		}
		return os.Symlink(target, dst)
	}
	if info.IsDir() {
		if err := os.MkdirAll(dst, permOrDefault(int64(info.Mode()), 0o755)); err != nil {
			return err
		}
		entries, err := os.ReadDir(src)
		if err != nil {
			return err
		}
		for _, entry := range entries {
			if err := copyTreeEntry(filepath.Join(src, entry.Name()), filepath.Join(dst, entry.Name())); err != nil {
				return err
			}
		}
		return nil
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, permOrDefault(int64(info.Mode()), 0o644))
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(out, in)
	closeErr := out.Close()
	if copyErr != nil {
		return copyErr
	}
	return closeErr
}
