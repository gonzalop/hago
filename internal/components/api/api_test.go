package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gonzalop/hago/internal/auth"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/coreconfig"
	"github.com/gonzalop/hago/internal/httpapi"
	"github.com/gonzalop/hago/internal/template"
)

func TestAPITemplate(t *testing.T) {
	h := core.New(core.Options{ConfigDir: t.TempDir()})
	cfg := coreconfig.New(h, coreconfig.Options{})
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
	env := template.NewProductionEnv(h, cfg, nil)
	if err := Setup(h, cfg, srv, env); err != nil {
		t.Fatal(err)
	}
	_ = h.States.Set("sensor.temp", "21.5", nil, core.SetOptions{})

	post := func(body string, authed bool) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/template", strings.NewReader(body))
		if authed {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		return rec
	}

	// Requires auth.
	if rec := post(`{"template":"hi"}`, false); rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthed status = %d, want 401", rec.Code)
	}

	// Renders state + variables as raw text.
	rec := post(`{"template":"{{ name }}={{ states('sensor.temp') }}","variables":{"name":"T"}}`, true)
	if rec.Code != http.StatusOK || rec.Body.String() != "T=21.5" {
		t.Fatalf("render = %d %q, want 200 %q", rec.Code, rec.Body.String(), "T=21.5")
	}

	// Invalid JSON -> 400.
	if rec := post(`{bad`, true); rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid json status = %d, want 400", rec.Code)
	}

	// Non-object JSON -> 400.
	if rec := post(`[1,2]`, true); rec.Code != http.StatusBadRequest {
		t.Fatalf("non-object json status = %d, want 400", rec.Code)
	}

	// Template syntax error -> 400.
	if rec := post(`{"template":"{{ 1 + }}"}`, true); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "Error rendering template:") {
		t.Fatalf("syntax error = %d %q", rec.Code, rec.Body.String())
	}
}
