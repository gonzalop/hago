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

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/httpapi"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
	"github.com/gonzalop/hago/internal/ulid"
)

// Domain is the integration's domain.
const Domain = "file_upload"

// maxSize is MAX_SIZE.
const maxSize = 100 << 20

// ErrNotFound is process_uploaded_file's ValueError.
var ErrNotFound = errors.New("File does not exist")

var unsafeName = regexp.MustCompile(`~|\.\.|/|\\`)

// Store holds the uploaded files by id.
//
// shortcut: files are kept in memory, not in a temporary directory; the
// uploads so far are certificates and keys.
type Store struct {
	hass     *core.Hass
	uploadMu sync.Mutex
	mu       sync.Mutex
	files    map[string][]byte
}

// Setup registers the view.
func Setup(h *core.Hass, srv *httpapi.Server) (*Store, error) {
	s := &Store{hass: h, files: map[string][]byte{}}
	return s, srv.RegisterView(&httpapi.View{URL: "/api/file_upload", Name: "api:file_upload", MaxBodySize: maxSize,
		Methods: map[string]httpapi.HandlerFunc{"POST": s.post, "DELETE": s.delete}})
}

// Take is process_uploaded_file: the file's content, removed from the
// store.
func (s *Store) Take(id string) ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	b, ok := s.files[id]
	if !ok {
		return nil, ErrNotFound
	}
	delete(s.files, id)
	return b, nil
}

func (s *Store) post(w http.ResponseWriter, r *http.Request) error {
	s.uploadMu.Lock()
	defer s.uploadMu.Unlock()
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
	b, err := io.ReadAll(part)
	if err != nil {
		return err
	}
	id := ulid.HexAt(s.hass.Now())
	s.mu.Lock()
	s.files[id] = b
	s.mu.Unlock()
	return httpapi.JSON(w, r, http.StatusOK, pyval.DictOf("file_id", id))
}

var deleteSchema = schema.NewDict(schema.PreventExtra, schema.F(schema.Required("file_id"), schema.Str))

func (s *Store) delete(w http.ResponseWriter, r *http.Request) error {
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
