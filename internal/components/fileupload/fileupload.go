// Package fileupload is the file_upload integration: /api/file_upload
// keeps a posted file until a flow takes it (process_uploaded_file).
package fileupload

import (
	"errors"
	"io"
	"mime"
	"net/http"
	"regexp"
	"sync"
	"time"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/httpapi"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
	"github.com/gonzalop/hago/internal/ulid"
)

// Domain is the integration's domain.
const Domain = "file_upload"

const (
	// maxSize is MAX_SIZE per uploaded file.
	maxSize = 100 << 20
	// maxTotalSize bounds aggregate RAM used across unconsumed uploads.
	maxTotalSize = 256 << 20
	// maxFileCount caps the number of concurrent pending uploads.
	maxFileCount = 64
	// fileTTL evicts unconsumed uploads after this duration.
	fileTTL = 10 * time.Minute
)

// ErrNotFound is process_uploaded_file's ValueError.
var ErrNotFound = errors.New("File does not exist")

var unsafeName = regexp.MustCompile(`~|\.\.|/|\\`)

type uploadedFile struct {
	data    []byte
	created time.Time
}

// Store holds the uploaded files by id.
//
// shortcut: files are kept in memory, not in a temporary directory; the
// uploads so far are certificates and keys.
type Store struct {
	hass       *core.Hass
	mu         sync.Mutex
	files      map[string]uploadedFile
	totalBytes int64
}

// Setup registers the view.
func Setup(h *core.Hass, srv *httpapi.Server) (*Store, error) {
	s := &Store{hass: h, files: map[string]uploadedFile{}}
	return s, srv.RegisterView(&httpapi.View{URL: "/api/file_upload", Name: "api:file_upload", MaxBodySize: maxSize,
		Methods: map[string]httpapi.HandlerFunc{"POST": s.post, "DELETE": s.delete}})
}

func (s *Store) pruneLocked(now time.Time) {
	for id, f := range s.files {
		if now.Sub(f.created) > fileTTL {
			s.totalBytes -= int64(len(f.data))
			delete(s.files, id)
		}
	}
}

// Take is process_uploaded_file: the file's content, removed from the
// store.
func (s *Store) Take(id string) ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pruneLocked(s.hass.Now())
	f, ok := s.files[id]
	if !ok {
		return nil, ErrNotFound
	}
	s.totalBytes -= int64(len(f.data))
	delete(s.files, id)
	return f.data, nil
}

func requireAdmin(r *http.Request) error {
	u := httpapi.Info(r).User
	if u == nil || !u.IsAdmin() {
		return &core.Unauthorized{}
	}
	return nil
}

func (s *Store) post(w http.ResponseWriter, r *http.Request) error {
	if err := requireAdmin(r); err != nil {
		return err
	}
	mr, err := r.MultipartReader()
	if err != nil {
		return schema.Errorf("Expected a file")
	}
	part, err := mr.NextPart()
	if err != nil || part.FormName() != "file" {
		return schema.Errorf("Expected a file")
	}
	// The raw filename: Part.FileName drops the directories.
	_, params, _ := mime.ParseMediaType(part.Header.Get("Content-Disposition"))
	name, ok := params["filename"]
	if !ok {
		return schema.Errorf("Expected a file")
	}
	if name == "" || name == "." || unsafeName.ReplaceAllString(name, "") != name {
		return &httpapi.StatusError{Code: http.StatusBadRequest}
	}
	b, err := io.ReadAll(io.LimitReader(part, maxSize+1))
	if err != nil {
		return err
	}
	if len(b) > maxSize {
		return &httpapi.StatusError{Code: http.StatusRequestEntityTooLarge}
	}
	now := s.hass.Now()
	id := ulid.HexAt(now)
	s.mu.Lock()
	s.pruneLocked(now)
	if len(s.files) >= maxFileCount || s.totalBytes+int64(len(b)) > maxTotalSize {
		s.mu.Unlock()
		return &httpapi.StatusError{Code: http.StatusRequestEntityTooLarge}
	}
	s.files[id] = uploadedFile{data: b, created: now}
	s.totalBytes += int64(len(b))
	s.mu.Unlock()
	return httpapi.JSON(w, r, http.StatusOK, pyval.DictOf("file_id", id))
}

var deleteSchema = schema.NewDict(schema.PreventExtra, schema.F(schema.Required("file_id"), schema.Str))

func (s *Store) delete(w http.ResponseWriter, r *http.Request) error {
	if err := requireAdmin(r); err != nil {
		return err
	}
	d, err := httpapi.ReadJSON(w, r, s.hass.Log, deleteSchema, false)
	if d == nil {
		return err
	}
	id, _ := d.GetStr("file_id")
	if _, err := s.Take(id.(string)); err != nil {
		return &httpapi.StatusError{Code: http.StatusNotFound}
	}
	return httpapi.JSONMessage(w, r, http.StatusOK, "File deleted", "")
}
