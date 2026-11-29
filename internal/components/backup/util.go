package backup

import (
	"archive/tar"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/gonzalop/hago/internal/securetar"
)

// ArchiveMeta matches the schema of ./backup.json inside Home Assistant backup
// tar archives.
type ArchiveMeta struct {
	Addons        []AddonInfo        `json:"addons,omitempty"`
	Compressed    bool               `json:"compressed"`
	Date          string             `json:"date"`
	Extra         map[string]any     `json:"extra,omitempty"`
	Folders       []string           `json:"folders,omitempty"`
	HomeAssistant *HomeAssistantMeta `json:"homeassistant,omitempty"`
	Name          string             `json:"name"`
	Protected     bool               `json:"protected"`
	Slug          string             `json:"slug"`
	Type          string             `json:"type"`
	Version       int                `json:"version"`
}

// HomeAssistantMeta is the "homeassistant" section inside backup.json.
type HomeAssistantMeta struct {
	ExcludeDatabase bool   `json:"exclude_database"`
	Version         string `json:"version"`
}

// GenerateBackupID matches HA's _generate_backup_id:
// sha1(f"{date} - {name}".lower()).hexdigest()[:8].
func GenerateBackupID(dateStr, name string) string {
	sum := sha1.Sum([]byte(strings.ToLower(dateStr + " - " + name)))
	return hex.EncodeToString(sum[:])[:8]
}

// ValidateSafeName validates a backup name against path-traversal or empty/dot
// values matching HA's PureWindowsPath(name).name check.
func ValidateSafeName(name string) error {
	if name == "" || name == "." || name == ".." || strings.ContainsAny(name, `/\`) {
		return fmt.Errorf("%w: invalid backup name %q", ErrInvalidBackupFilename, name)
	}
	// Also guard Windows drive-letter colon prefixes like "C:foo" matching PureWindowsPath.
	if len(name) >= 2 && name[1] == ':' {
		return fmt.Errorf("%w: invalid backup name %q", ErrInvalidBackupFilename, name)
	}
	return nil
}

// SuggestedFilenameFromNameDate computes HA's suggested filename:
// "_".join(f"{name} {date.strftime('%Y-%m-%d %H.%M %S%f')}.tar".split()).
func SuggestedFilenameFromNameDate(name, dateStr string) (string, error) {
	if err := ValidateSafeName(name); err != nil {
		return "", err
	}
	t, err := ParseBackupDate(dateStr)
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrInvalidBackupFilename, err)
	}
	micros := t.Nanosecond() / 1000
	formatted := fmt.Sprintf("%s %s %02d%06d.tar",
		name,
		t.Format("2006-01-02 15.04"),
		t.Second(),
		micros,
	)
	fields := strings.Fields(formatted)
	out := strings.Join(fields, "_")
	if err := ValidateSafeName(strings.TrimSuffix(out, ".tar")); err != nil {
		return "", err
	}
	return out, nil
}

// SuggestedFilename computes the filename for backup.
func SuggestedFilename(backup AgentBackup) (string, error) {
	return SuggestedFilenameFromNameDate(backup.Name, backup.Date)
}

// ParseBackupDate parses RFC3339 / ISO-8601 timestamps stored in backup.json.
func ParseBackupDate(s string) (time.Time, error) {
	for _, layout := range []string{
		time.RFC3339Nano,
		time.RFC3339,
		"2006-01-02T15:04:05.999999999",
		"2006-01-02T15:04:05",
	} {
		if t, err := time.Parse(layout, s); err == nil {
			return t, nil
		}
	}
	return time.Time{}, fmt.Errorf("invalid backup timestamp %q", s)
}

// ReadBackup parses backup.json from backupPath on disk and returns its AgentBackup.
func ReadBackup(backupPath string) (AgentBackup, error) {
	st, err := os.Stat(backupPath)
	if err != nil {
		return AgentBackup{}, err
	}
	f, err := os.Open(backupPath)
	if err != nil {
		return AgentBackup{}, err
	}
	defer func() { _ = f.Close() }()

	meta, err := ReadBackupJSON(f)
	if err != nil {
		return AgentBackup{}, err
	}
	return backupFromJSON(meta, st.Size())
}

// ReadBackupJSON extracts and decodes backup.json from an outer backup tar stream.
func ReadBackupJSON(r io.Reader) (*ArchiveMeta, error) {
	tr := tar.NewReader(r)
	for {
		hdr, err := tr.Next()
		if err != nil {
			if errors.Is(err, io.EOF) {
				return nil, fmt.Errorf("%w: backup.json not found in tar file", ErrBackupReaderWriter)
			}
			return nil, err
		}
		if securetar.CleanMemberName(hdr.Name) == "backup.json" {
			raw, err := io.ReadAll(io.LimitReader(tr, 16<<20))
			if err != nil {
				return nil, err
			}
			var meta ArchiveMeta
			if err := json.Unmarshal(raw, &meta); err != nil {
				return nil, err
			}
			if meta.Slug == "" || meta.Date == "" || meta.Name == "" {
				return nil, fmt.Errorf("%w: backup.json missing required fields", ErrBackupReaderWriter)
			}
			if err := ValidateSafeName(meta.Slug); err != nil {
				return nil, err
			}
			return &meta, nil
		}
	}
}

func backupFromJSON(meta *ArchiveMeta, size int64) (AgentBackup, error) {
	if err := ValidateSafeName(meta.Name); err != nil {
		return AgentBackup{}, err
	}
	folders := make([]Folder, 0, len(meta.Folders))
	for _, f := range meta.Folders {
		if f == "homeassistant" {
			continue
		}
		folders = append(folders, Folder(f))
	}
	var haIncluded bool
	var haVersion *string
	var dbIncluded bool
	if meta.HomeAssistant != nil && meta.HomeAssistant.Version != "" {
		haIncluded = true
		v := meta.HomeAssistant.Version
		haVersion = &v
		dbIncluded = !meta.HomeAssistant.ExcludeDatabase
	}
	extra := meta.Extra
	if extra == nil {
		extra = map[string]any{}
	}
	dateStr := meta.Date
	if reqDate, ok := extra["supervisor.backup_request_date"].(string); ok && reqDate != "" {
		dateStr = reqDate
	}
	addons := meta.Addons
	if addons == nil {
		addons = []AddonInfo{}
	}

	return AgentBackup{
		Addons:                addons,
		BackupID:              meta.Slug,
		Date:                  dateStr,
		DatabaseIncluded:      dbIncluded,
		ExtraMetadata:         extra,
		Folders:               folders,
		HomeAssistantIncluded: haIncluded,
		HomeAssistantVersion:  haVersion,
		Name:                  meta.Name,
		Protected:             meta.Protected,
		Size:                  size,
	}, nil
}

// ValidatePassword checks whether password decrypts homeassistant.tar[.gz] inside
// backupPath, matching HA's validate_password.
func ValidatePassword(backupPath, password string) (bool, error) {
	f, err := os.Open(backupPath)
	if err != nil {
		return false, err
	}
	defer func() { _ = f.Close() }()
	err = ValidateStream(f, password, true)
	if err == nil {
		return true, nil
	}
	if errors.Is(err, ErrIncorrectPassword) || errors.Is(err, securetar.ErrInvalidPassword) || errors.Is(err, securetar.ErrRead) {
		return false, nil
	}
	return false, err
}

// ValidateStream validates an encrypted (or plain, when full is true) outer
// backup tar stream. When basic is true, only password/header/first-block validity
// of homeassistant.tar[.gz] is checked; when false, the entire inner archive is
// decrypted and scanned end-to-end.
func ValidateStream(r io.Reader, password string, basic bool) error {
	tr := tar.NewReader(r)
	var keyCtx *securetar.RootKeyContext
	if password != "" {
		keyCtx = securetar.NewRootKeyContext(password)
	}
	checked := false
	for {
		hdr, err := tr.Next()
		if err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return err
		}
		name := securetar.CleanMemberName(hdr.Name)
		if !strings.HasSuffix(name, ".tar") && !strings.HasSuffix(name, ".tgz") && !strings.HasSuffix(name, ".tar.gz") {
			continue
		}
		compressed := strings.HasSuffix(name, ".tgz") || strings.HasSuffix(name, ".tar.gz")
		// Peek to see if this inner tar has a SecureTar magic or encrypted v1 data.
		encrypted := password != ""
		if !encrypted {
			// Still inspect header bytes: if SecureTar v2/v3 magic is present without
			// password, report ErrIncorrectPassword immediately.
			var head [16]byte
			n, _ := io.ReadFull(tr, head[:])
			if n >= len(securetar.Magic) && string(head[:len(securetar.Magic)]) == securetar.Magic {
				return ErrIncorrectPassword
			}
			// Reassemble stream to verify tar/gzip validity anyway.
			combined := io.MultiReader(
				strings.NewReader(string(head[:n])),
				tr,
			)
			if err := securetar.ValidateInnerTar(combined, hdr.Size, false, compressed, nil, basic); err != nil {
				return err
			}
		} else {
			if err := securetar.ValidateInnerTar(tr, hdr.Size, true, compressed, keyCtx, basic); err != nil {
				if errors.Is(err, securetar.ErrInvalidPassword) || errors.Is(err, securetar.ErrRead) {
					return ErrIncorrectPassword
				}
				if errors.Is(err, securetar.ErrUnsupportedVersion) {
					return ErrUnsupportedVersion
				}
				return err
			}
		}
		checked = true
		if basic {
			return nil
		}
	}
	if !checked {
		return fmt.Errorf("%w: no inner tar files found in backup", ErrBackupReaderWriter)
	}
	return nil
}

// ValidatePasswordStream validates whether password decrypts the backup stream r
// and supports streaming decrypt-on-download (SecureTar v2/v3 with plaintext size).
func ValidatePasswordStream(r io.Reader, password string) error {
	tr := tar.NewReader(r)
	keyCtx := securetar.NewRootKeyContext(password)
	for {
		hdr, err := tr.Next()
		if err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return err
		}
		name := securetar.CleanMemberName(hdr.Name)
		if !strings.HasSuffix(name, ".tar") && !strings.HasSuffix(name, ".tgz") && !strings.HasSuffix(name, ".tar.gz") {
			continue
		}
		dr, stHdr, err := securetar.OpenDecryptReader(tr, hdr.Size, keyCtx)
		if err != nil {
			if errors.Is(err, securetar.ErrInvalidPassword) || errors.Is(err, securetar.ErrRead) {
				return ErrIncorrectPassword
			}
			return err
		}
		if stHdr.Version < 2 {
			return ErrDecryptOnDownloadNotSupported
		}
		var one [1]byte
		if _, err := io.ReadFull(dr, one[:]); err != nil && !errors.Is(err, io.EOF) {
			if errors.Is(err, securetar.ErrInvalidPassword) || errors.Is(err, securetar.ErrRead) {
				return ErrIncorrectPassword
			}
			return err
		}
		return nil
	}
	return fmt.Errorf("%w: no inner tar files found in backup", ErrBackupReaderWriter)
}

// DecryptBackup streams an encrypted backup from r, decrypts inner tar archives
// (v2/v3), rewrites backup.json with protected=false, and writes the resulting
// unencrypted backup tar to w.
func DecryptBackup(r io.Reader, w io.Writer, password string) error {
	tr := tar.NewReader(r)
	tw := tar.NewWriter(w)
	keyCtx := securetar.NewRootKeyContext(password)

	for {
		hdr, err := tr.Next()
		if err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return err
		}
		cleaned := securetar.CleanMemberName(hdr.Name)
		if cleaned == "backup.json" {
			raw, err := io.ReadAll(io.LimitReader(tr, 4<<20))
			if err != nil {
				return err
			}
			var meta map[string]any
			if err := json.Unmarshal(raw, &meta); err != nil {
				return err
			}
			meta["protected"] = false
			updated, err := json.Marshal(meta)
			if err != nil {
				return err
			}
			outHdr := *hdr
			outHdr.Size = int64(len(updated))
			outHdr.Format = tar.FormatPAX
			if err := tw.WriteHeader(&outHdr); err != nil {
				return err
			}
			if _, err := tw.Write(updated); err != nil {
				return err
			}
			continue
		}
		if !strings.HasSuffix(cleaned, ".tar") && !strings.HasSuffix(cleaned, ".tgz") && !strings.HasSuffix(cleaned, ".tar.gz") {
			outHdr := *hdr
			if err := tw.WriteHeader(&outHdr); err != nil {
				return err
			}
			if hdr.Size > 0 {
				if _, err := io.Copy(tw, tr); err != nil {
					return err
				}
			}
			continue
		}
		dr, stHdr, err := securetar.OpenDecryptReader(tr, hdr.Size, keyCtx)
		if err != nil {
			if errors.Is(err, securetar.ErrInvalidPassword) || errors.Is(err, securetar.ErrRead) {
				return ErrIncorrectPassword
			}
			return err
		}
		if stHdr.Version < 2 {
			return ErrDecryptOnDownloadNotSupported
		}
		outHdr := *hdr
		outHdr.Size = int64(stHdr.PlaintextSize)
		outHdr.Format = tar.FormatPAX
		if err := tw.WriteHeader(&outHdr); err != nil {
			return err
		}
		if _, err := io.Copy(tw, dr); err != nil {
			if errors.Is(err, securetar.ErrInvalidPassword) || errors.Is(err, securetar.ErrRead) {
				return ErrIncorrectPassword
			}
			return err
		}
	}
	return tw.Close()
}

// cleanSafeRel cleans a tar member path and verifies it is relative and does
// not traverse above the archive root. Returns "." for the root directory.
func cleanSafeRel(tarMember string) (string, error) {
	if strings.HasPrefix(tarMember, "/") || strings.Contains(tarMember, "\x00") {
		return "", fmt.Errorf("%w: path escapes target directory: %s", ErrBackupReaderWriter, tarMember)
	}
	cleaned := path.Clean(strings.ReplaceAll(tarMember, `\`, "/"))
	if cleaned == ".." || strings.HasPrefix(cleaned, "../") || strings.HasPrefix(cleaned, "/") {
		return "", fmt.Errorf("%w: path escapes target directory: %s", ErrBackupReaderWriter, tarMember)
	}
	if cleaned == "" {
		return ".", nil
	}
	return cleaned, nil
}

// cleanSafeJoin joins root and tarMember safely, rejecting absolute paths and
// path traversal ("..").
func cleanSafeJoin(root, tarMember string) (string, error) {
	cleaned, err := cleanSafeRel(tarMember)
	if err != nil {
		return "", err
	}
	if cleaned == "." {
		return root, nil
	}
	joined := filepath.Join(root, filepath.FromSlash(cleaned))
	rootClean := filepath.Clean(root)
	if joined != rootClean && !strings.HasPrefix(joined, rootClean+string(filepath.Separator)) {
		return "", fmt.Errorf("%w: path escapes target directory: %s", ErrBackupReaderWriter, tarMember)
	}
	return joined, nil
}

// validateSymlinkTarget verifies that a tar symlink's target is relative and
// resolves within the archive root (and within "data/" when the symlink itself
// lives under "data/", since "data/" is applied directly to configDir).
func validateSymlinkTarget(tarMember, linkname string) error {
	relMember, err := cleanSafeRel(tarMember)
	if err != nil {
		return err
	}
	if relMember == "." {
		return fmt.Errorf("%w: invalid symlink member path: %s", ErrBackupReaderWriter, tarMember)
	}
	if linkname == "" || strings.Contains(linkname, "\x00") {
		return fmt.Errorf("%w: invalid symlink target for %s", ErrBackupReaderWriter, tarMember)
	}
	normLink := strings.ReplaceAll(linkname, `\`, "/")
	if strings.HasPrefix(normLink, "/") {
		return fmt.Errorf("%w: symlink target escapes archive root: %s -> %s", ErrBackupReaderWriter, tarMember, linkname)
	}
	resolved := path.Clean(path.Join(path.Dir(relMember), normLink))
	if resolved == ".." || strings.HasPrefix(resolved, "../") || strings.HasPrefix(resolved, "/") {
		return fmt.Errorf("%w: symlink target escapes archive root: %s -> %s", ErrBackupReaderWriter, tarMember, linkname)
	}
	if strings.HasPrefix(relMember, "data/") && resolved != "data" && !strings.HasPrefix(resolved, "data/") {
		return fmt.Errorf("%w: symlink target escapes data directory: %s -> %s", ErrBackupReaderWriter, tarMember, linkname)
	}
	return nil
}
