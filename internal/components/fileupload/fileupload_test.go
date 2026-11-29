package fileupload

import (
	"bytes"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/httpapi"
)

type testUser struct{ admin bool }

func (u *testUser) UserID() string  { return "u1" }
func (u *testUser) IsActive() bool  { return true }
func (u *testUser) IsAdmin() bool   { return u.admin }
func (u *testUser) LocalOnly() bool { return false }

func newMultipartUpload(t *testing.T, filename, content string) (*http.Request, error) {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	fw, err := mw.CreateFormFile("file", filename)
	if err != nil {
		return nil, err
	}
	if _, err := fw.Write([]byte(content)); err != nil {
		return nil, err
	}
	if err := mw.Close(); err != nil {
		return nil, err
	}
	req := httptest.NewRequest(http.MethodPost, "/api/file_upload", &buf)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	return req, nil
}

func withUser(r *http.Request, admin bool) *http.Request {
	return httpapi.WithInfo(r, &httpapi.RequestInfo{User: &testUser{admin: admin}})
}

func TestFileUploadRequiresAdmin(t *testing.T) {
	h := core.New(core.Options{Log: slog.New(slog.DiscardHandler)})
	s := &Store{hass: h, files: map[string]uploadedFile{}}

	req, err := newMultipartUpload(t, "cert.pem", "hello")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.post(httptest.NewRecorder(), withUser(req, false)); err == nil {
		t.Fatal("expected Unauthorized for non-admin POST")
	}

	delReq := httptest.NewRequest(http.MethodDelete, "/api/file_upload", strings.NewReader(`{"file_id":"abc"}`))
	if err := s.delete(httptest.NewRecorder(), withUser(delReq, false)); err == nil {
		t.Fatal("expected Unauthorized for non-admin DELETE")
	}
}

type testClock func() time.Time

func (f testClock) Now() time.Time { return f() }

func TestFileUploadQuotaAndTTL(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	h := core.New(core.Options{
		Clock: testClock(func() time.Time { return now }),
		Log:   slog.New(slog.DiscardHandler),
	})
	s := &Store{hass: h, files: map[string]uploadedFile{}}

	for range maxFileCount {
		req, err := newMultipartUpload(t, "a.txt", "x")
		if err != nil {
			t.Fatal(err)
		}
		if err := s.post(httptest.NewRecorder(), withUser(req, true)); err != nil {
			t.Fatalf("unexpected error under quota: %v", err)
		}
		now = now.Add(time.Millisecond)
	}

	req, err := newMultipartUpload(t, "overflow.txt", "x")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.post(httptest.NewRecorder(), withUser(req, true)); err == nil {
		t.Fatal("expected error exceeding maxFileCount")
	}

	now = now.Add(fileTTL + time.Second)
	req2, err := newMultipartUpload(t, "after_ttl.txt", "ok")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.post(httptest.NewRecorder(), withUser(req2, true)); err != nil {
		t.Fatalf("expected upload to succeed after TTL expiry, got: %v", err)
	}
}
