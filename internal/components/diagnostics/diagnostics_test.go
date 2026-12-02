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
	"github.com/gonzalop/hago/internal/pyval"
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
		Hass:          h,
		Registries:    reg,
		ConfigEntries: entries,
	})
	if _, err := reg.Issues.GetOrCreate("sun", "sun_issue", registry.IssueCreate{
		Severity:       registry.SeverityWarning,
		TranslationKey: "sun_warn",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := reg.Issues.GetOrCreate("other", "other_issue", registry.IssueCreate{
		Severity:       registry.SeverityError,
		TranslationKey: "other_err",
	}); err != nil {
		t.Fatal(err)
	}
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
	haInfo, _ := body["home_assistant"].(map[string]any)
	if haInfo["version"] == "" || haInfo["python_version"] == "" || haInfo["timezone"] == "" {
		t.Fatalf("incomplete home_assistant info: %v", haInfo)
	}
	issues, _ := body["issues"].([]any)
	if len(issues) != 1 {
		t.Fatalf("issues = %v, want 1 sun issue", issues)
	}
	if iss, _ := issues[0].(map[string]any); iss["issue_id"] != "sun_issue" {
		t.Fatalf("issue = %v, want sun_issue", iss)
	}

	redacted := RedactData(map[string]any{
		"token":  "secret",
		"empty":  "",
		"nilval": nil,
		"nested": map[string]any{"password": "pw", "ok": "keep"},
		"list":   []any{map[string]any{"token": "s2"}},
	}, "token", "password", "empty", "nilval").(map[string]any)
	if redacted["token"] != Redacted || redacted["empty"] != "" || redacted["nilval"] != nil {
		t.Fatalf("unexpected redaction: %v", redacted)
	}
	if redacted["nested"].(map[string]any)["password"] != Redacted || redacted["nested"].(map[string]any)["ok"] != "keep" {
		t.Fatalf("unexpected nested redaction: %v", redacted["nested"])
	}
	if redacted["list"].([]any)[0].(map[string]any)["token"] != Redacted {
		t.Fatalf("unexpected list redaction: %v", redacted["list"])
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

	// Cross-entry device isolation: device from another entry returns 404.
	entry2, err := entries.Add(context.Background(), configentries.NewEntry{
		Domain: "sun",
		Title:  "Sun 2",
	})
	if err != nil {
		t.Fatal(err)
	}
	req4 := httptest.NewRequest(http.MethodGet, "/api/diagnostics/config_entry/"+entry2.EntryID+"/device/"+dev.ID, nil)
	req4.SetPathValue("d_type", "config_entry")
	req4.SetPathValue("d_id", entry2.EntryID)
	req4.SetPathValue("sub_type", "device")
	req4.SetPathValue("sub_id", dev.ID)
	req4 = httpapi.WithInfo(req4, &httpapi.RequestInfo{User: &testUser{admin: true}})
	err = d.httpDownload(httptest.NewRecorder(), req4)
	if !errors.As(err, &se) || se.Code != http.StatusNotFound {
		t.Fatalf("cross-entry device err = %v, want 404", err)
	}
}

func TestRedactDataPyvalAndSanitizeFilename(t *testing.T) {
	in := pyval.DictOf(
		"token", "secret",
		"empty", "",
		"nilval", nil,
		"nested", pyval.DictOf("password", "pw", "keep", "ok"),
		"list", pyval.NewList(pyval.DictOf("token", "s2"), "plain"),
	)
	out := RedactData(in, "token", "password", "empty", "nilval").(*pyval.Dict)
	if v, _ := out.GetStr("token"); v != Redacted {
		t.Fatalf("token = %v, want %q", v, Redacted)
	}
	if v, _ := out.GetStr("empty"); v != "" {
		t.Fatalf("empty = %v, want empty string", v)
	}
	if v, ok := out.GetStr("nilval"); !ok || v != nil {
		t.Fatalf("nilval = %v (%v), want nil", v, ok)
	}
	nested, _ := out.GetStr("nested")
	nd := nested.(*pyval.Dict)
	if v, _ := nd.GetStr("password"); v != Redacted {
		t.Fatalf("nested.password = %v, want %q", v, Redacted)
	}
	if v, _ := nd.GetStr("keep"); v != "ok" {
		t.Fatalf("nested.keep = %v, want ok", v)
	}
	listVal, _ := out.GetStr("list")
	lst := listVal.(*pyval.List)
	if v, _ := lst.Items[0].(*pyval.Dict).GetStr("token"); v != Redacted {
		t.Fatalf("list[0].token = %v, want %q", v, Redacted)
	}
	if lst.Items[1] != "plain" {
		t.Fatalf("list[1] = %v, want plain", lst.Items[1])
	}
	if RedactData((*pyval.Dict)(nil), "token") != nil {
		t.Fatal("nil *pyval.Dict should return nil")
	}
	if RedactData((*pyval.List)(nil), "token") != nil {
		t.Fatal("nil *pyval.List should return nil")
	}

	got := sanitizeFilename("a\"b\rc\nd/e\\f.json")
	if got != "a_b_c_d_e_f.json" {
		t.Fatalf("sanitizeFilename = %q, want a_b_c_d_e_f.json", got)
	}
}
