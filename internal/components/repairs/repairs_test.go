package repairs

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/coder/websocket"

	"github.com/gonzalop/hago/internal/auth"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/flow"
	"github.com/gonzalop/hago/internal/form"
	"github.com/gonzalop/hago/internal/httpapi"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
	"github.com/gonzalop/hago/internal/schema"
	"github.com/gonzalop/hago/internal/wsapi"
)

type fakeEntries map[string]*registry.ConfigEntry

func (f fakeEntries) Get(id string) *registry.ConfigEntry { return f[id] }

func TestRepairsHideDisabledConfigEntryIssues(t *testing.T) {
	h := core.New(core.Options{ConfigDir: t.TempDir(), Log: slog.New(slog.DiscardHandler)})
	reg := registry.New(h, registry.Options{
		ConfigEntries: fakeEntries{
			"enabled-1":  {EntryID: "enabled-1", Domain: "demo"},
			"disabled-1": {EntryID: "disabled-1", Domain: "demo", DisabledBy: new("user")},
		},
	})
	am, err := auth.New(h, auth.Options{})
	if err != nil {
		t.Fatal(err)
	}
	admin, err := am.CreateUser("Admin", []string{auth.GroupIDAdmin}, nil)
	if err != nil {
		t.Fatal(err)
	}
	clientID := "http://test"
	rt, err := am.CreateRefreshToken(admin, auth.RefreshTokenCreate{ClientID: &clientID})
	if err != nil {
		t.Fatal(err)
	}
	token, err := am.CreateAccessToken(rt, nil)
	if err != nil {
		t.Fatal(err)
	}

	srv := httpapi.NewServer(h, &httpapi.ServerConfig{}, httpapi.Options{Auth: am.HTTPAuth()})
	ws, err := wsapi.Setup(h, wsapi.Options{Auth: am, HTTP: srv, Log: h.Log})
	if err != nil {
		t.Fatal(err)
	}
	Setup(Options{Hass: h, Issues: reg.Issues, WS: ws, HTTP: srv})

	_, _ = reg.Issues.GetOrCreate("demo", "visible_issue", registry.IssueCreate{
		ConfigEntryID:  new("enabled-1"),
		IsFixable:      true,
		Severity:       registry.SeverityWarning,
		TranslationKey: "visible",
	})
	_, _ = reg.Issues.GetOrCreate("demo", "hidden_issue", registry.IssueCreate{
		ConfigEntryID:  new("disabled-1"),
		IsFixable:      true,
		Severity:       registry.SeverityWarning,
		TranslationKey: "hidden",
	})

	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	ctx := context.Background()
	conn, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(ts.URL, "http")+"/api/websocket", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.CloseNow() }()

	// auth_required -> auth -> auth_ok
	if _, _, err := conn.Read(ctx); err != nil {
		t.Fatal(err)
	}
	authMsg, _ := json.Marshal(map[string]any{"type": "auth", "access_token": token})
	if err := conn.Write(ctx, websocket.MessageText, authMsg); err != nil {
		t.Fatal(err)
	}
	if _, _, err := conn.Read(ctx); err != nil {
		t.Fatal(err)
	}

	// Call repairs/list_issues.
	reqMsg, _ := json.Marshal(map[string]any{"id": 1, "type": "repairs/list_issues"})
	if err := conn.Write(ctx, websocket.MessageText, reqMsg); err != nil {
		t.Fatal(err)
	}
	_, raw, err := conn.Read(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var resp struct {
		Success bool `json:"success"`
		Result  struct {
			Issues []struct {
				IssueID string `json:"issue_id"`
			} `json:"issues"`
		} `json:"result"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		t.Fatal(err)
	}
	if !resp.Success {
		t.Fatalf("repairs/list_issues failed: %s", raw)
	}
	if len(resp.Result.Issues) != 1 || resp.Result.Issues[0].IssueID != "visible_issue" {
		t.Fatalf("issues = %+v, want only visible_issue", resp.Result.Issues)
	}
}

func TestRepairConfirmFlowHTTP(t *testing.T) {
	dir := t.TempDir()
	h := core.New(core.Options{ConfigDir: dir, Log: slog.New(slog.DiscardHandler)})
	reg := registry.New(h, registry.Options{})
	am, err := auth.New(h, auth.Options{})
	if err != nil {
		t.Fatal(err)
	}
	admin, err := am.CreateUser("Admin", []string{auth.GroupIDAdmin}, nil)
	if err != nil {
		t.Fatal(err)
	}
	nonAdmin, err := am.CreateUser("Guest", []string{auth.GroupIDUser}, nil)
	if err != nil {
		t.Fatal(err)
	}
	clientID := "http://test"
	adminToken, err := am.CreateRefreshToken(admin, auth.RefreshTokenCreate{ClientID: &clientID})
	if err != nil {
		t.Fatal(err)
	}
	adminJWT, err := am.CreateAccessToken(adminToken, nil)
	if err != nil {
		t.Fatal(err)
	}
	guestToken, err := am.CreateRefreshToken(nonAdmin, auth.RefreshTokenCreate{ClientID: &clientID})
	if err != nil {
		t.Fatal(err)
	}
	guestJWT, err := am.CreateAccessToken(guestToken, nil)
	if err != nil {
		t.Fatal(err)
	}

	_, _ = reg.Issues.GetOrCreate("demo", "fix_me", registry.IssueCreate{
		IsFixable:               true,
		Severity:                registry.SeverityWarning,
		TranslationKey:          "fix_me_key",
		TranslationPlaceholders: pyval.DictOf("name", "Sensor A"),
	})
	_, _ = reg.Issues.GetOrCreate("demo", "not_fixable", registry.IssueCreate{
		IsFixable:      false,
		Severity:       registry.SeverityWarning,
		TranslationKey: "not_fixable_key",
	})

	srv := httpapi.NewServer(h, &httpapi.ServerConfig{}, httpapi.Options{Auth: am.HTTPAuth()})
	Setup(Options{Hass: h, Issues: reg.Issues, HTTP: srv})

	do := func(method, path, token string, body any) *httptest.ResponseRecorder {
		var buf bytes.Buffer
		if body != nil {
			_ = json.NewEncoder(&buf).Encode(body)
		}
		req := httptest.NewRequest(method, path, &buf)
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		w := httptest.NewRecorder()
		srv.Handler().ServeHTTP(w, req)
		return w
	}

	// Non-admin is forbidden.
	w := do(http.MethodPost, "/api/repairs/issues/fix", guestJWT, map[string]any{
		"handler": "demo", "issue_id": "fix_me",
	})
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("non-admin status = %d, want 401", w.Code)
	}

	// Non-fixable issue returns 400.
	w = do(http.MethodPost, "/api/repairs/issues/fix", adminJWT, map[string]any{
		"handler": "demo", "issue_id": "not_fixable",
	})
	if w.Code != http.StatusBadRequest {
		t.Fatalf("non-fixable status = %d, want 400: %s", w.Code, w.Body.String())
	}

	// Start confirm repair flow.
	w = do(http.MethodPost, "/api/repairs/issues/fix", adminJWT, map[string]any{
		"handler": "demo", "issue_id": "fix_me",
	})
	if w.Code != http.StatusOK {
		t.Fatalf("init flow status = %d, want 200: %s", w.Code, w.Body.String())
	}
	var step map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &step); err != nil {
		t.Fatal(err)
	}
	if step["type"] != "form" || step["step_id"] != "confirm" {
		t.Fatalf("init step = %v, want form/confirm", step)
	}
	flowID, _ := step["flow_id"].(string)
	if flowID == "" {
		t.Fatalf("missing flow_id in %v", step)
	}

	// Submit confirm step -> create_entry and deletes issue.
	w = do(http.MethodPost, "/api/repairs/issues/fix/"+flowID, adminJWT, map[string]any{})
	if w.Code != http.StatusOK {
		t.Fatalf("confirm flow status = %d, want 200: %s", w.Code, w.Body.String())
	}
	var done map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &done); err != nil {
		t.Fatal(err)
	}
	if done["type"] != "create_entry" {
		t.Fatalf("confirm result = %v, want create_entry", done)
	}
	if reg.Issues.Get("demo", "fix_me") != nil {
		t.Error("issue should be deleted after completing fix flow")
	}

	// Aborting a flow preserves the issue.
	_, _ = reg.Issues.GetOrCreate("demo", "abort_me", registry.IssueCreate{
		IsFixable:      true,
		Severity:       registry.SeverityWarning,
		TranslationKey: "abort_key",
	})
	w = do(http.MethodPost, "/api/repairs/issues/fix", adminJWT, map[string]any{
		"handler": "demo", "issue_id": "abort_me",
	})
	if w.Code != http.StatusOK {
		t.Fatalf("init abort flow status = %d", w.Code)
	}
	_ = json.Unmarshal(w.Body.Bytes(), &step)
	flowID = step["flow_id"].(string)
	w = do(http.MethodDelete, "/api/repairs/issues/fix/"+flowID, adminJWT, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("delete flow status = %d: %s", w.Code, w.Body.String())
	}
	if reg.Issues.Get("demo", "abort_me") == nil {
		t.Error("issue should remain after aborting fix flow")
	}
}

func TestRepairCustomHandlerFlow(t *testing.T) {
	h := core.New(core.Options{ConfigDir: t.TempDir(), Log: slog.New(slog.DiscardHandler)})
	reg := registry.New(h, registry.Options{})
	am, err := auth.New(h, auth.Options{})
	if err != nil {
		t.Fatal(err)
	}
	admin, err := am.CreateUser("Admin", []string{auth.GroupIDAdmin}, nil)
	if err != nil {
		t.Fatal(err)
	}
	clientID := "http://test"
	rt, err := am.CreateRefreshToken(admin, auth.RefreshTokenCreate{ClientID: &clientID})
	if err != nil {
		t.Fatal(err)
	}
	token, err := am.CreateAccessToken(rt, nil)
	if err != nil {
		t.Fatal(err)
	}

	_, _ = reg.Issues.GetOrCreate("custom_dom", "migrate_cfg", registry.IssueCreate{
		IsFixable:      true,
		Severity:       registry.SeverityError,
		TranslationKey: "migrate_cfg",
		Data:           pyval.DictOf("target", "v2"),
	})

	srv := httpapi.NewServer(h, &httpapi.ServerConfig{}, httpapi.Options{Auth: am.HTTPAuth()})
	rep := Setup(Options{Hass: h, Issues: reg.Issues, HTTP: srv})

	var gotIssueID, gotTarget, gotSubmitted string
	rep.RegisterHandler("custom_dom", func(f *flow.Flow, issueID string, data *pyval.Dict) (flow.Handler, error) {
		gotIssueID = issueID
		if v, ok := data.GetStr("target"); ok {
			gotTarget = pyval.Str(v)
		}
		stepSchema := form.New(form.Field{Key: schema.Required("answer"), Value: form.Str})
		choose := func(input *pyval.Dict) (*flow.Result, error) {
			if input != nil {
				if v, ok := input.GetStr("answer"); ok {
					gotSubmitted = pyval.Str(v)
				}
				return f.CreateEntry(flow.EntryOpts{Data: input}), nil
			}
			return f.ShowForm(flow.FormOpts{StepID: "choose", Schema: stepSchema}), nil
		}
		return flow.Steps{
			"init":   func(_ *pyval.Dict) (*flow.Result, error) { return choose(nil) },
			"choose": choose,
		}, nil
	})

	do := func(method, path string, body any) *httptest.ResponseRecorder {
		var buf bytes.Buffer
		if body != nil {
			_ = json.NewEncoder(&buf).Encode(body)
		}
		req := httptest.NewRequest(method, path, &buf)
		req.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		srv.Handler().ServeHTTP(w, req)
		return w
	}

	w := do(http.MethodPost, "/api/repairs/issues/fix", map[string]any{
		"handler": "custom_dom", "issue_id": "migrate_cfg",
	})
	if w.Code != http.StatusOK {
		t.Fatalf("init custom flow status = %d: %s", w.Code, w.Body.String())
	}
	var step map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &step); err != nil {
		t.Fatal(err)
	}
	if step["step_id"] != "choose" {
		t.Fatalf("step_id = %v, want choose", step["step_id"])
	}
	if gotIssueID != "migrate_cfg" || gotTarget != "v2" {
		t.Errorf("factory args = (%q, %q), want (migrate_cfg, v2)", gotIssueID, gotTarget)
	}
	flowID := step["flow_id"].(string)

	// GET returns the current form step.
	w = do(http.MethodGet, "/api/repairs/issues/fix/"+flowID, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("GET flow status = %d: %s", w.Code, w.Body.String())
	}

	// Invalid JSON returns 400 and must NOT advance the flow.
	badReq := httptest.NewRequest(http.MethodPost, "/api/repairs/issues/fix/"+flowID, strings.NewReader("{bad"))
	badReq.Header.Set("Authorization", "Bearer "+token)
	badW := httptest.NewRecorder()
	srv.Handler().ServeHTTP(badW, badReq)
	if badW.Code != http.StatusBadRequest {
		t.Fatalf("invalid JSON status = %d, want 400: %s", badW.Code, badW.Body.String())
	}
	if gotSubmitted != "" {
		t.Fatalf("invalid JSON advanced flow: gotSubmitted = %q", gotSubmitted)
	}
	if reg.Issues.Get("custom_dom", "migrate_cfg") == nil {
		t.Fatal("issue should still exist after invalid JSON POST")
	}

	// POST submits the answer, finishes the flow, and deletes the issue.
	w = do(http.MethodPost, "/api/repairs/issues/fix/"+flowID, map[string]any{"answer": "yes"})
	if w.Code != http.StatusOK {
		t.Fatalf("POST flow status = %d: %s", w.Code, w.Body.String())
	}
	if gotSubmitted != "yes" {
		t.Errorf("submitted answer = %q, want yes", gotSubmitted)
	}
	if reg.Issues.Get("custom_dom", "migrate_cfg") != nil {
		t.Error("issue should be deleted after custom repair flow completes")
	}
}
