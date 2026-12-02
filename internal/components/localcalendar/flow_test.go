package localcalendar

import (
	"bytes"
	"context"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/gonzalop/hago/internal/auth"
	"github.com/gonzalop/hago/internal/components/calendar"
	"github.com/gonzalop/hago/internal/components/fileupload"
	"github.com/gonzalop/hago/internal/configentries"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/flow"
	"github.com/gonzalop/hago/internal/httpapi"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
)

func TestConfigFlowEmptyDuplicateAndRemove(t *testing.T) {
	loc := time.UTC
	now := time.Date(2026, 6, 15, 10, 0, 0, 0, loc)
	_, m, ce, dir := newTestEnv(t, now, loc)

	// 1. Init flow -> user form
	res, err := ce.Flows().Init(Domain, pyval.DictOf("source", configentries.SourceUser), nil)
	if err != nil {
		t.Fatalf("Init: %v", err)
	}
	if res.Type != flow.Form || res.StepID != configentries.SourceUser {
		t.Fatalf("got (%v, %q), want (form, user)", res.Type, res.StepID)
	}

	// 2. Submit user form -> creates entry and loads entity
	res, err = ce.Flows().Configure(res.FlowID, pyval.DictOf(ConfCalendarName, "My Trips"))
	if err != nil {
		t.Fatalf("Configure: %v", err)
	}
	if res.Type != flow.CreateEntry || res.Title == nil || *res.Title != "My Trips" {
		t.Fatalf("got (%v, %v), want (create_entry, My Trips)", res.Type, res.Title)
	}
	ent := m.Component(calendar.Domain).Entity("calendar.my_trips").(*Entity)
	if err := ent.CreateEvent(context.Background(), calendar.EventInput{
		Summary:   "Flight",
		AllDay:    true,
		StartDate: pyval.Date{Year: 2026, Month: 7, Day: 1},
		EndDate:   pyval.Date{Year: 2026, Month: 7, Day: 2},
	}); err != nil {
		t.Fatalf("CreateEvent: %v", err)
	}
	icsPath := filepath.Join(dir, ".storage", "local_calendar.my_trips.ics")
	if _, err := os.Stat(icsPath); err != nil {
		t.Fatalf("expected persisted ICS file at %s: %v", icsPath, err)
	}

	// 3. Duplicate calendar name -> aborts already_configured
	res2, err := ce.Flows().Init(Domain, pyval.DictOf("source", configentries.SourceUser), nil)
	if err != nil {
		t.Fatalf("Init dup: %v", err)
	}
	res2, err = ce.Flows().Configure(res2.FlowID, pyval.DictOf(ConfCalendarName, "My Trips"))
	if err != nil {
		t.Fatalf("Configure dup: %v", err)
	}
	if res2.Type != flow.Abort || res2.Reason != "already_configured" {
		t.Fatalf("got (%v, %q), want (abort, already_configured)", res2.Type, res2.Reason)
	}

	// 4. Remove entry -> deletes ICS file on disk
	entries := ce.Entries(Domain, false, false)
	if len(entries) != 1 {
		t.Fatalf("expected 1 entry, got %d", len(entries))
	}
	if _, err := ce.Remove(context.Background(), entries[0].EntryID); err != nil {
		t.Fatalf("Remove: %v", err)
	}
	if _, err := os.Stat(icsPath); !os.IsNotExist(err) {
		t.Fatalf("expected ICS file removed, stat err=%v", err)
	}
}

func TestConfigFlowImportICS(t *testing.T) {
	loc := time.UTC
	now := time.Date(2026, 6, 15, 10, 0, 0, 0, loc)
	dir := t.TempDir()
	h := core.New(core.Options{ConfigDir: dir, Clock: fixedClock{t: now}})
	h.SetTimeZone(loc)
	am, err := auth.New(h, auth.Options{})
	if err != nil {
		t.Fatalf("auth.New: %v", err)
	}
	u, err := am.CreateUser("Admin", []string{auth.GroupIDAdmin}, nil)
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	cid := "http://test"
	rt, err := am.CreateRefreshToken(u, auth.RefreshTokenCreate{ClientID: &cid})
	if err != nil {
		t.Fatalf("CreateRefreshToken: %v", err)
	}
	tok, err := am.CreateAccessToken(rt, nil)
	if err != nil {
		t.Fatalf("CreateAccessToken: %v", err)
	}
	srv := httpapi.NewServer(h, &httpapi.ServerConfig{}, httpapi.Options{Auth: am.HTTPAuth()})
	uploads, err := fileupload.Setup(h, srv)
	if err != nil {
		t.Fatalf("fileupload.Setup: %v", err)
	}

	ce := configentries.New(h, configentries.Options{})
	reg := registry.New(h, registry.Options{ConfigEntries: ce})
	m := entity.NewManager(h, reg, entity.Options{})
	calendar.Setup(m)
	ce.Attach(configentries.Env{Entities: m, Registries: reg, Component: m.Component})
	Register(Options{Hass: h, Entities: m, ConfigEntries: ce, Uploads: uploads})

	uploadFile := func(filename, content string) string {
		t.Helper()
		var body bytes.Buffer
		mw := multipart.NewWriter(&body)
		fw, err := mw.CreateFormFile("file", filename)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = fw.Write([]byte(content))
		_ = mw.Close()
		req := httptest.NewRequest(http.MethodPost, "/api/file_upload", &body)
		req.Header.Set("Content-Type", mw.FormDataContentType())
		req.Header.Set("Authorization", "Bearer "+tok)
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("upload status=%d body=%s", rec.Code, rec.Body.String())
		}
		var out struct {
			FileID string `json:"file_id"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out.FileID
	}

	// Start flow and choose import_ics_file.
	res, err := ce.Flows().Init(Domain, pyval.DictOf("source", configentries.SourceUser), nil)
	if err != nil {
		t.Fatalf("Init: %v", err)
	}
	res, err = ce.Flows().Configure(res.FlowID, pyval.DictOf(
		ConfCalendarName, "Holidays",
		ConfImport, AttrImportICSFile,
	))
	if err != nil {
		t.Fatalf("Configure user: %v", err)
	}
	if res.Type != flow.Form || res.StepID != "import_ics_file" {
		t.Fatalf("got (%v, %q), want (form, import_ics_file)", res.Type, res.StepID)
	}

	// Invalid ICS -> form error invalid_ics_file.
	badID := uploadFile("bad.ics", "not a calendar")
	res, err = ce.Flows().Configure(res.FlowID, pyval.DictOf(ConfICSFile, badID))
	if err != nil {
		t.Fatalf("Configure bad ics: %v", err)
	}
	if res.Type != flow.Form || res.Errors == nil {
		t.Fatalf("expected form error for bad ics, got %#v", res)
	}
	if gotErr, _ := res.Errors.StrOK(ConfICSFile); gotErr != "invalid_ics_file" {
		t.Fatalf("expected invalid_ics_file, got %q", gotErr)
	}

	// Valid ICS -> creates entry and loads event.
	validICS := "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nBEGIN:VEVENT\r\nUID:h1\r\nDTSTART;VALUE=DATE:20260615\r\nDTEND;VALUE=DATE:20260616\r\nSUMMARY:Founders Day\r\nEND:VEVENT\r\nEND:VCALENDAR\r\n"
	goodID := uploadFile("holidays.ics", validICS)
	res, err = ce.Flows().Configure(res.FlowID, pyval.DictOf(ConfICSFile, goodID))
	if err != nil {
		t.Fatalf("Configure valid ics: %v", err)
	}
	if res.Type != flow.CreateEntry {
		t.Fatalf("expected create_entry, got %v", res.Type)
	}
	st := h.States.Get("calendar.holidays")
	if st == nil || st.State != "on" {
		t.Fatalf("expected calendar.holidays state=on, got %#v", st)
	}
	if msg, _ := st.Attributes.StrOK(calendar.AttrMessage); msg != "Founders Day" {
		t.Fatalf("expected message=Founders Day, got %q", msg)
	}
}
