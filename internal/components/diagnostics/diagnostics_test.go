package diagnostics

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gonzalop/hago/internal/configentries"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/httpapi"
	"github.com/gonzalop/hago/internal/registry"
)

type testUser struct{ admin bool }

func (u *testUser) UserID() string  { return "u1" }
func (u *testUser) IsActive() bool  { return true }
func (u *testUser) IsAdmin() bool   { return u.admin }
func (u *testUser) LocalOnly() bool { return false }

func TestDiagnosticsListGetAndDownload(t *testing.T) {
	dir := t.TempDir()
	h := core.New(core.Options{ConfigDir: dir, Log: slog.New(slog.DiscardHandler)})
	entries := configentries.New(h, configentries.Options{})
	reg := registry.New(h, registry.Options{ConfigEntries: entries})
	entry, err := entries.Add(context.Background(), configentries.NewEntry{
		Domain: "sun",
		Title:  "Sun",
	})
	if err != nil {
		t.Fatal(err)
	}
	dev, err := reg.Devices.GetOrCreate(entry.EntryID, registry.DeviceInfo{
		Identifiers: [][2]string{{"sun", entry.EntryID}},
		Name:        registry.Set(new("Sun")),
	})
	if err != nil {
		t.Fatal(err)
	}

	d := Setup(Options{
		Registries:    reg,
		ConfigEntries: entries,
	})
	d.Register("sun", Platform{
		ConfigEntry: func(_ context.Context, e *registry.ConfigEntry) (any, error) {
			return map[string]any{"entry_id": e.EntryID}, nil
		},
		Device: func(_ context.Context, _ *registry.ConfigEntry, dv *registry.DeviceEntry) (any, error) {
			return map[string]any{"device_id": dv.ID}, nil
		},
	})

	// Test config_entry download.
	req := httptest.NewRequest(http.MethodGet, "/api/diagnostics/config_entry/"+entry.EntryID, nil)
	req.SetPathValue("d_type", "config_entry")
	req.SetPathValue("d_id", entry.EntryID)
	req = httpapi.WithInfo(req, &httpapi.RequestInfo{User: &testUser{admin: true}})
	rec := httptest.NewRecorder()
	if err := d.httpDownload(rec, req); err != nil {
		t.Fatalf("config_entry download err = %v", err)
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("config_entry download status = %d, want 200", rec.Code)
	}
	if cd := rec.Header().Get("Content-Disposition"); !strings.Contains(cd, "config_entry-sun-"+entry.EntryID+".json") {
		t.Fatalf("Content-Disposition = %q", cd)
	}
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	data, _ := body["data"].(map[string]any)
	if data["entry_id"] != entry.EntryID {
		t.Fatalf("data = %v", data)
	}

	// Test device download.
	req2 := httptest.NewRequest(http.MethodGet, "/api/diagnostics/config_entry/"+entry.EntryID+"/device/"+dev.ID, nil)
	req2.SetPathValue("d_type", "config_entry")
	req2.SetPathValue("d_id", entry.EntryID)
	req2.SetPathValue("sub_type", "device")
	req2.SetPathValue("sub_id", dev.ID)
	req2 = httpapi.WithInfo(req2, &httpapi.RequestInfo{User: &testUser{admin: true}})
	rec2 := httptest.NewRecorder()
	if err := d.httpDownload(rec2, req2); err != nil {
		t.Fatalf("device download err = %v", err)
	}
	if rec2.Code != http.StatusOK {
		t.Fatalf("device download status = %d, want 200", rec2.Code)
	}
	var body2 map[string]any
	if err := json.Unmarshal(rec2.Body.Bytes(), &body2); err != nil {
		t.Fatal(err)
	}
	data2, _ := body2["data"].(map[string]any)
	if data2["device_id"] != dev.ID {
		t.Fatalf("device data = %v", data2)
	}

	// Non-admin rejected.
	req3 := httptest.NewRequest(http.MethodGet, "/api/diagnostics/config_entry/"+entry.EntryID, nil)
	req3.SetPathValue("d_type", "config_entry")
	req3.SetPathValue("d_id", entry.EntryID)
	req3 = httpapi.WithInfo(req3, &httpapi.RequestInfo{User: &testUser{admin: false}})
	rec3 := httptest.NewRecorder()
	err = d.httpDownload(rec3, req3)
	var se *httpapi.StatusError
	if !errors.As(err, &se) || se.Code != http.StatusUnauthorized {
		t.Fatalf("non-admin err = %v, want 401", err)
	}
}
