package backup

import (
	"errors"
	"io"
	"mime"
	"net/http"
	"os"

	"github.com/gonzalop/hago/internal/httpapi"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/slug"
)

// maxUploadBodySize bounds multipart backup uploads cleanly above typical tar sizes.
const maxUploadBodySize = 10 << 30 // 10 GiB

// RegisterHTTPViews registers /api/backup/download/{backup_id} and /api/backup/upload.
func RegisterHTTPViews(m *Manager, srv *httpapi.Server) error {
	if m == nil || srv == nil {
		return nil
	}
	if err := srv.RegisterView(&httpapi.View{
		URL:  "/api/backup/download/{backup_id}",
		Name: "api:backup:download",
		Methods: map[string]httpapi.HandlerFunc{
			http.MethodGet: m.handleDownload,
		},
	}); err != nil {
		return err
	}
	return srv.RegisterView(&httpapi.View{
		URL:         "/api/backup/upload",
		Name:        "api:backup:upload",
		MaxBodySize: maxUploadBodySize,
		Methods: map[string]httpapi.HandlerFunc{
			http.MethodPost: m.handleUpload,
		},
	})
}

func requireAdminUser(w http.ResponseWriter, r *http.Request) bool {
	ri := httpapi.Info(r)
	if ri.User == nil || !ri.User.IsAdmin() {
		httpapi.WriteError(w, http.StatusUnauthorized)
		return false
	}
	return true
}

func (m *Manager) handleDownload(w http.ResponseWriter, r *http.Request) error {
	if !requireAdminUser(w, r) {
		return nil
	}
	backupID := r.PathValue("backup_id")
	agentID := r.URL.Query().Get("agent_id")
	if agentID == "" {
		httpapi.WriteError(w, http.StatusBadRequest)
		return nil
	}
	password := r.URL.Query().Get("password")

	if _, ok := m.Agents()[agentID]; !ok {
		httpapi.WriteError(w, http.StatusBadRequest)
		return nil
	}

	meta, rc, isLocal, localPath, err := m.OpenBackupDownload(r.Context(), backupID, agentID)
	if err != nil {
		if errors.Is(err, ErrBackupNotFound) || errors.Is(err, os.ErrNotExist) {
			httpapi.WriteError(w, http.StatusNotFound)
			return nil
		}
		return err
	}
	if rc != nil {
		defer func() { _ = rc.Close() }()
	}

	filename := slug.Slugify(meta.Name, "_")
	if filename == "" {
		filename = slug.Slugify(backupID, "_")
	}
	if filename == "" {
		filename = "backup"
	}
	setHeaders := func() {
		w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": filename + ".tar"}))
		w.Header().Set("Content-Type", "application/x-tar")
	}

	if password == "" || !meta.Protected {
		if isLocal {
			f, err := os.Open(localPath)
			if err != nil {
				if errors.Is(err, os.ErrNotExist) {
					httpapi.WriteError(w, http.StatusNotFound)
					return nil
				}
				return err
			}
			defer func() { _ = f.Close() }()
			setHeaders()
			w.WriteHeader(http.StatusOK)
			_, err = io.Copy(w, f)
			return err
		}
		setHeaders()
		w.WriteHeader(http.StatusOK)
		_, err = io.Copy(w, rc)
		return err
	}

	var src io.Reader = rc
	if isLocal {
		f, err := os.Open(localPath)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				httpapi.WriteError(w, http.StatusNotFound)
				return nil
			}
			return err
		}
		defer func() { _ = f.Close() }()
		src = f
	}

	if err := os.MkdirAll(m.tempDir, 0o755); err != nil {
		return err
	}
	// Stage decrypted output to a temp file so header/password failures return clean
	// HTTP errors instead of corrupting a 200 OK body mid-stream.
	tmp, err := os.CreateTemp(m.tempDir, ".decrypt-*.tar")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer func() {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
	}()

	if err := DecryptBackup(src, tmp, password); err != nil {
		if errors.Is(err, ErrIncorrectPassword) || errors.Is(err, ErrDecryptOnDownloadNotSupported) {
			httpapi.WriteError(w, http.StatusBadRequest)
			return nil
		}
		return err
	}
	if _, err := tmp.Seek(0, io.SeekStart); err != nil {
		return err
	}
	setHeaders()
	w.WriteHeader(http.StatusOK)
	_, err = io.Copy(w, tmp)
	return err
}

func (m *Manager) handleUpload(w http.ResponseWriter, r *http.Request) error {
	if !requireAdminUser(w, r) {
		return nil
	}
	return m.handleUploadPost(w, r)
}

func (m *Manager) handleUploadPost(w http.ResponseWriter, r *http.Request) error {
	agentIDs := r.URL.Query()["agent_id"]
	if len(agentIDs) == 0 {
		httpapi.WriteError(w, http.StatusBadRequest)
		return nil
	}
	mr, err := r.MultipartReader()
	if err != nil {
		httpapi.WriteError(w, http.StatusBadRequest)
		return nil
	}
	part, err := mr.NextPart()
	if err != nil {
		httpapi.WriteError(w, http.StatusBadRequest)
		return nil
	}
	defer func() { _ = part.Close() }()

	_, params, _ := mime.ParseMediaType(part.Header.Get("Content-Disposition"))
	filename := params["filename"]
	if filename == "" {
		filename = part.FileName()
	}

	backupID, err := m.ReceiveBackup(r.Context(), agentIDs, filename, part)
	if err != nil {
		if errors.Is(err, ErrInvalidBackupFilename) {
			return &httpapi.StatusError{Code: http.StatusBadRequest, Text: err.Error()}
		}
		if errors.Is(err, ErrBackupManager) {
			return &httpapi.StatusError{Code: http.StatusInternalServerError, Text: "Can't upload backup file: " + err.Error()}
		}
		return &httpapi.StatusError{Code: http.StatusInternalServerError, Text: "Can't upload backup file: " + err.Error()}
	}
	return httpapi.JSON(w, r, http.StatusCreated, pyval.DictOf("backup_id", backupID))
}
