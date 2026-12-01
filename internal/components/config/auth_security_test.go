package config

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gonzalop/hago/internal/auth"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/httpapi"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/wsapi"
)

func TestNonOwnerAdminCannotUpdateOwner(t *testing.T) {
	h := core.New(core.Options{ConfigDir: t.TempDir(), Log: slog.New(slog.DiscardHandler)})
	am, err := auth.New(h, auth.Options{})
	if err != nil {
		t.Fatal(err)
	}
	owner, err := am.CreateUser("Owner", []string{auth.GroupIDAdmin}, nil)
	if err != nil {
		t.Fatal(err)
	}
	otherAdmin, err := am.CreateUser("OtherAdmin", []string{auth.GroupIDAdmin}, nil)
	if err != nil {
		t.Fatal(err)
	}
	comp := &Component{auth: am}
	conn := &wsapi.Conn{User: otherAdmin, Hass: h}
	msg := &wsapi.Msg{
		ID: 1,
		Data: pyval.DictOf(
			"user_id", owner.ID,
			"group_ids", pyval.NewList(auth.GroupIDUser),
			"local_only", true,
		),
	}
	err = comp.authUpdate(conn, msg)
	if _, ok := errors.AsType[*core.Unauthorized](err); !ok {
		t.Fatalf("authUpdate by non-owner admin on owner returned %v, want *core.Unauthorized", err)
	}
	if !owner.IsAdmin() || owner.LocalOnly() {
		t.Fatalf("owner was modified despite unauthorized error: admin=%v localOnly=%v", owner.IsAdmin(), owner.LocalOnly())
	}
}

func TestNonOwnerAdminBlockedFromOwnerOnlyAuthCommands(t *testing.T) {
	h := core.New(core.Options{ConfigDir: t.TempDir(), Log: slog.New(slog.DiscardHandler)})
	am, err := auth.New(h, auth.Options{})
	if err != nil {
		t.Fatal(err)
	}
	owner, err := am.CreateUser("Owner", []string{auth.GroupIDAdmin}, nil)
	if err != nil {
		t.Fatal(err)
	}
	otherAdmin, err := am.CreateUser("OtherAdmin", []string{auth.GroupIDAdmin}, nil)
	if err != nil {
		t.Fatal(err)
	}
	comp := &Component{auth: am}
	conn := &wsapi.Conn{User: otherAdmin, Hass: h}

	if err := comp.providerCreate(conn, &wsapi.Msg{
		ID:   1,
		Data: pyval.DictOf("user_id", owner.ID, "username", "owner_u", "password", "secret"),
	}); !isUnauthorized(err) {
		t.Fatalf("providerCreate by non-owner admin returned %v, want *core.Unauthorized", err)
	}
	if err := comp.adminChangePassword(conn, &wsapi.Msg{
		ID:   2,
		Data: pyval.DictOf("user_id", owner.ID, "password", "newpass"),
	}); !isUnauthorized(err) {
		t.Fatalf("adminChangePassword by non-owner admin returned %v, want *core.Unauthorized", err)
	}
	if err := comp.adminChangeUsername(conn, &wsapi.Msg{
		ID:   3,
		Data: pyval.DictOf("user_id", owner.ID, "username", "renamed"),
	}); !isUnauthorized(err) {
		t.Fatalf("adminChangeUsername by non-owner admin returned %v, want *core.Unauthorized", err)
	}
}

func isUnauthorized(err error) bool {
	_, ok := errors.AsType[*core.Unauthorized](err)
	return ok
}

func TestCheckConfigView(t *testing.T) {
	h := core.New(core.Options{ConfigDir: t.TempDir(), Log: slog.New(slog.DiscardHandler)})
	am, err := auth.New(h, auth.Options{})
	if err != nil {
		t.Fatal(err)
	}
	admin, _ := am.CreateUser("Admin", []string{auth.GroupIDAdmin}, nil)
	regular, _ := am.CreateUser("Regular", []string{auth.GroupIDUser}, nil)

	var errsOut, warnsOut string
	srv := httpapi.NewServer(h, &httpapi.ServerConfig{}, httpapi.Options{Auth: am.HTTPAuth()})
	if err := registerCheckConfig(srv, func() (string, string) { return errsOut, warnsOut }); err != nil {
		t.Fatal(err)
	}
	handler := srv.Handler()

	tokenFor := func(u *auth.User) string {
		rt, err := am.CreateRefreshToken(u, auth.RefreshTokenCreate{ClientID: new("http://test/")})
		if err != nil {
			t.Fatal(err)
		}
		tok, err := am.CreateAccessToken(rt, nil)
		if err != nil {
			t.Fatal(err)
		}
		return tok
	}
	adminTok := tokenFor(admin)
	regularTok := tokenFor(regular)

	doReq := func(tok string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/config/core/check_config", nil)
		if tok != "" {
			req.Header.Set("Authorization", "Bearer "+tok)
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}

	// Non-admin user must be rejected with 401 Unauthorized.
	if rec := doReq(regularTok); rec.Code != http.StatusUnauthorized {
		t.Fatalf("non-admin check_config status = %d, want 401", rec.Code)
	}

	// Valid config.
	errsOut, warnsOut = "", ""
	rec := doReq(adminTok)
	if rec.Code != http.StatusOK {
		t.Fatalf("valid check_config status = %d, want 200", rec.Code)
	}
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body["result"] != "valid" || body["errors"] != nil || body["warnings"] != nil {
		t.Fatalf("valid response = %v", body)
	}

	// Invalid config with errors and warnings.
	errsOut, warnsOut = "bad yaml", "deprecated key"
	rec = doReq(adminTok)
	if rec.Code != http.StatusOK {
		t.Fatalf("invalid check_config status = %d, want 200", rec.Code)
	}
	body = nil
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body["result"] != "invalid" || body["errors"] != "bad yaml" || body["warnings"] != "deprecated key" {
		t.Fatalf("invalid response = %v", body)
	}
}
